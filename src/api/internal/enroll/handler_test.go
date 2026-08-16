package enroll

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/asymmetric-effort/convocate/internal/httputil"
)

// authed builds a request carrying both an authenticated principal and the
// bearer token the handler is expected to forward to OpenBao.
func authed(method, target, body, username, token string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if username != "" {
		ctx := httputil.ContextWithPrincipal(r.Context(), &httputil.Principal{Username: username})
		r = r.WithContext(ctx)
	}
	return r
}

func TestHandlerPutAndGet(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	w := httptest.NewRecorder()
	put(w, authed(http.MethodPut, "/api/v1/enroll",
		`{"oauthToken":"`+goodOAuth+`","githubToken":"`+goodGitHub+`"}`, "alice", "caller-token"))
	if w.Code != http.StatusOK {
		t.Fatalf("put status = %d, body %s", w.Code, w.Body)
	}
	if f.token != "caller-token" {
		t.Fatalf("handler wrote as %q, not as the caller", f.token)
	}

	w = httptest.NewRecorder()
	getStatus(w, authed(http.MethodGet, "/api/v1/enroll", "", "alice", "caller-token"))
	if w.Code != http.StatusOK {
		t.Fatalf("get status = %d", w.Code)
	}
	var st Status
	json.Unmarshal(w.Body.Bytes(), &st)
	if !st.HasOAuth || !st.HasGitHub {
		t.Fatalf("expected both enrolled, got %+v", st)
	}
	if strings.Contains(w.Body.String(), goodOAuth) {
		t.Fatalf("response leaked a token: %s", w.Body)
	}
}

func TestHandlerEnrollsCallerNotRequestedUser(t *testing.T) {
	f := &fakeBao{}
	srv := f.server(t)
	_ = srv

	// A body naming somebody else must not redirect the write. The owner comes
	// from the authenticated principal and from nowhere else.
	w := httptest.NewRecorder()
	put(w, authed(http.MethodPut, "/api/v1/enroll?owner=bob",
		`{"oauthToken":"`+goodOAuth+`","owner":"bob","username":"bob"}`, "alice", "tok"))
	if w.Code != http.StatusOK {
		t.Fatalf("put status = %d, body %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	getStatus(w, authed(http.MethodGet, "/api/v1/enroll", "", "alice", "tok"))
	var st Status
	json.Unmarshal(w.Body.Bytes(), &st)
	if st.Owner != "alice" {
		t.Fatalf("owner = %q, want alice", st.Owner)
	}
}

func TestHandlerDelete(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	w := httptest.NewRecorder()
	del(w, authed(http.MethodDelete, "/api/v1/enroll", "", "alice", "tok"))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, body %s", w.Code, w.Body)
	}
}

func TestHandlerRejectsUnauthenticated(t *testing.T) {
	t.Setenv("OPENBAO_ADDR", "http://127.0.0.1:1")

	for _, c := range []struct {
		name            string
		username, token string
	}{
		{"no principal", "", "tok"},
		{"no bearer", "alice", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, h := range []http.HandlerFunc{getStatus, put, del} {
				w := httptest.NewRecorder()
				h(w, authed(http.MethodGet, "/api/v1/enroll", "", c.username, c.token))
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d, want 401", w.Code)
				}
			}
		})
	}
}

func TestHandlerBadBody(t *testing.T) {
	f := &fakeBao{}
	f.server(t)

	w := httptest.NewRecorder()
	put(w, authed(http.MethodPut, "/api/v1/enroll", "{not json", "alice", "tok"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}

	// A well-formed body with nothing in it is a client error, not a 502.
	w = httptest.NewRecorder()
	put(w, authed(http.MethodPut, "/api/v1/enroll", `{}`, "alice", "tok"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty body status = %d, want 400", w.Code)
	}
}

func TestHandlerUpstreamFailure(t *testing.T) {
	f := &fakeBao{readStatus: http.StatusForbidden}
	f.server(t)

	w := httptest.NewRecorder()
	getStatus(w, authed(http.MethodGet, "/api/v1/enroll", "", "alice", "tok"))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}

	f2 := &fakeBao{delStatus: http.StatusInternalServerError}
	f2.server(t)
	w = httptest.NewRecorder()
	del(w, authed(http.MethodDelete, "/api/v1/enroll", "", "alice", "tok"))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("delete status = %d, want 502", w.Code)
	}
}

func TestCallerTokenFromQueryParam(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/enroll?token=qtok", nil)
	if got := callerToken(r); got != "qtok" {
		t.Fatalf("callerToken = %q, want qtok", got)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/v1/enroll", nil)
	r.Header.Set("Authorization", "Basic nope")
	if got := callerToken(r); got != "" {
		t.Fatalf("callerToken = %q, want empty", got)
	}
}

func TestRegisterWiresRoutes(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux)

	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		r := httptest.NewRequest(m, "/api/v1/enroll", nil)
		if _, pattern := mux.Handler(r); pattern == "" {
			t.Fatalf("%s /api/v1/enroll is not routed", m)
		}
	}
}
