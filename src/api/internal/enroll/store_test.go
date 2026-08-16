package enroll

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeBao is a minimal KV v2 stand-in: enough to exercise read, merge,
// check-and-set, and delete without a real OpenBao.
type fakeBao struct {
	data    map[string]string
	version int
	token   string // the token the last request presented
	// forced responses
	readStatus  int
	writeStatus int
	delStatus   int
	badJSON     bool
}

func (f *fakeBao) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.token = r.Header.Get("X-Vault-Token")

		switch {
		case r.Method == http.MethodDelete:
			if f.delStatus != 0 {
				w.WriteHeader(f.delStatus)
				return
			}
			f.data = nil
			f.version = 0
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodGet:
			if f.readStatus != 0 {
				w.WriteHeader(f.readStatus)
				return
			}
			if f.badJSON {
				io.WriteString(w, "{not json")
				return
			}
			if f.data == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"data": f.data,
					"metadata": map[string]any{
						"version": f.version, "created_time": "2026-08-15T00:00:00Z",
					},
				},
			})

		case r.Method == http.MethodPost:
			if f.writeStatus != 0 {
				w.WriteHeader(f.writeStatus)
				return
			}
			var body struct {
				Data    map[string]string `json:"data"`
				Options struct {
					CAS int `json:"cas"`
				} `json:"options"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if body.Options.CAS != f.version {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.data = body.Data
			f.version++
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Setenv("OPENBAO_ADDR", srv.URL)
	t.Cleanup(srv.Close)
	return srv
}

const (
	goodOAuth  = "sk-ant-oat01-abcdefghijklmnopqrstuvwxyz"
	goodGitHub = "ghp_abcdefghijklmnopqrstuvwxyz012345"
)

func TestPutThenStatus(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	st, err := Put("caller-token", "alice", goodOAuth, goodGitHub)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !st.HasOAuth || !st.HasGitHub {
		t.Fatalf("expected both tokens enrolled, got %+v", st)
	}

	// The write must act as the caller, not as some service identity.
	if f.token != "caller-token" {
		t.Fatalf("OpenBao saw token %q, want the caller's", f.token)
	}

	// Status must never carry a value back to the client.
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), goodOAuth) || strings.Contains(string(raw), goodGitHub) {
		t.Fatalf("status leaked a token value: %s", raw)
	}
}

func TestPutMergesRatherThanClobbers(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	if _, err := Put("tok", "alice", goodOAuth, goodGitHub); err != nil {
		t.Fatalf("first Put: %v", err)
	}
	// Rotating only the GitHub token must not silently drop the OAuth token —
	// otherwise the next run wakes up with no way to reach Anthropic.
	st, err := Put("tok", "alice", "", "ghp_zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz")
	if err != nil {
		t.Fatalf("second Put: %v", err)
	}
	if !st.HasOAuth {
		t.Fatal("OAuth token was dropped by a GitHub-only update")
	}
	if f.data[oauthTokenField] != goodOAuth {
		t.Fatalf("OAuth token changed: %q", f.data[oauthTokenField])
	}
	if f.data[githubTokenField] == goodGitHub {
		t.Fatal("GitHub token was not rotated")
	}
}

func TestPutConcurrentWriteConflicts(t *testing.T) {
	f := &fakeBao{data: map[string]string{}, version: 7}
	f.server(t)

	// Simulate another writer landing between our read and our write.
	f.writeStatus = http.StatusBadRequest
	_, err := Put("tok", "alice", goodOAuth, "")
	if err == nil || !strings.Contains(err.Error(), "concurrently") {
		t.Fatalf("expected a conflict error, got %v", err)
	}
}

func TestStatusNotEnrolled(t *testing.T) {
	f := &fakeBao{} // nil data => 404
	f.server(t)

	st, err := GetStatus("tok", "alice")
	if err != nil {
		t.Fatalf("GetStatus on an unenrolled user should not error: %v", err)
	}
	if st.HasOAuth || st.HasGitHub {
		t.Fatalf("expected nothing enrolled, got %+v", st)
	}
}

func TestPutRejects(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	cases := []struct{ name, oauth, github string }{
		{"nothing supplied", "", ""},
		{"whitespace-wrapped", " " + goodOAuth + " ", ""},
		{"embedded newline", "sk-ant-oat01-abc\ndefghijklmnopqrs", ""},
		{"too short", "sk-ant-oat01", ""},
		{"bad github token", "", "ghp_short"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Put("tok", "alice", c.oauth, c.github); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestOwnerValidatedBeforeAnyCall(t *testing.T) {
	// No server: if the owner were interpolated before validation, these would
	// attempt a request and fail with a connection error instead.
	t.Setenv("OPENBAO_ADDR", "http://127.0.0.1:1")

	if _, err := Put("tok", "../admin", goodOAuth, ""); err == nil {
		t.Fatal("Put accepted a traversing owner")
	}
	if _, err := GetStatus("tok", "../admin"); err == nil {
		t.Fatal("GetStatus accepted a traversing owner")
	}
	if err := Delete("tok", "../admin"); err == nil {
		t.Fatal("Delete accepted a traversing owner")
	}
}

func TestDelete(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	if _, err := Put("tok", "alice", goodOAuth, ""); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := Delete("tok", "alice"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	st, err := GetStatus("tok", "alice")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if st.HasOAuth {
		t.Fatal("token survived deletion")
	}
}

func TestDeleteMissingIsNotAnError(t *testing.T) {
	f := &fakeBao{delStatus: http.StatusNotFound}
	f.server(t)
	if err := Delete("tok", "alice"); err != nil {
		t.Fatalf("deleting an unenrolled user should succeed: %v", err)
	}
}

func TestOpenBaoErrorsSurface(t *testing.T) {
	t.Run("read error", func(t *testing.T) {
		f := &fakeBao{readStatus: http.StatusForbidden}
		f.server(t)
		if _, err := GetStatus("tok", "alice"); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("malformed read", func(t *testing.T) {
		f := &fakeBao{badJSON: true}
		f.server(t)
		if _, err := GetStatus("tok", "alice"); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("write error", func(t *testing.T) {
		f := &fakeBao{data: map[string]string{}, writeStatus: http.StatusInternalServerError}
		f.server(t)
		if _, err := Put("tok", "alice", goodOAuth, ""); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("delete error", func(t *testing.T) {
		f := &fakeBao{delStatus: http.StatusInternalServerError}
		f.server(t)
		if err := Delete("tok", "alice"); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		t.Setenv("OPENBAO_ADDR", "http://127.0.0.1:1")
		if _, err := GetStatus("tok", "alice"); err == nil {
			t.Fatal("expected an error")
		}
		if err := Delete("tok", "alice"); err == nil {
			t.Fatal("expected an error")
		}
	})
}

func TestOpenbaoAddrDefaultAndTrim(t *testing.T) {
	t.Setenv("OPENBAO_ADDR", "")
	if got := openbaoAddr(); got != "http://openbao.security.svc:8200" {
		t.Errorf("default addr = %q", got)
	}
	t.Setenv("OPENBAO_ADDR", "https://bao.example.com/")
	if got := openbaoAddr(); got != "https://bao.example.com" {
		t.Errorf("trailing slash not trimmed: %q", got)
	}
}

// A malformed OPENBAO_ADDR fails at request construction rather than at dial,
// which is a separate error path from an unreachable server.
func TestMalformedOpenBaoAddr(t *testing.T) {
	t.Setenv("OPENBAO_ADDR", "http://bad\x7fhost")

	if _, err := GetStatus("tok", "alice"); err == nil {
		t.Fatal("GetStatus: expected an error")
	}
	if _, err := Put("tok", "alice", goodOAuth, ""); err == nil {
		t.Fatal("Put: expected an error")
	}
	if err := Delete("tok", "alice"); err == nil {
		t.Fatal("Delete: expected an error")
	}
}

// OpenBao answers a successful KV write with either 200 or 204 depending on
// version and config; both must be accepted.
func TestWriteAcceptsNoContent(t *testing.T) {
	f := &fakeBao{data: map[string]string{}, writeStatus: http.StatusNoContent}
	f.server(t)
	if err := write("tok", "alice", map[string]string{oauthTokenField: goodOAuth}, 0); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestDeleteAcceptsOK(t *testing.T) {
	f := &fakeBao{delStatus: http.StatusOK}
	f.server(t)
	if err := Delete("tok", "alice"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestWriteMalformedAddr(t *testing.T) {
	// Put would fail at the read; call write directly to reach its own
	// request-construction path.
	t.Setenv("OPENBAO_ADDR", "http://bad\x7fhost")
	if err := write("tok", "alice", map[string]string{}, 0); err == nil {
		t.Fatal("expected an error")
	}
}

func TestReadHandlesNullData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"data":null,"metadata":{"version":3}}}`)
	}))
	defer srv.Close()
	t.Setenv("OPENBAO_ADDR", srv.URL)

	st, err := GetStatus("tok", "alice")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if st.HasOAuth || st.HasGitHub {
		t.Fatalf("expected nothing enrolled, got %+v", st)
	}
}
