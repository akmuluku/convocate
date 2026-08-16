package enroll

import (
	"net/http"
	"strings"

	"github.com/asymmetric-effort/convocate/internal/httputil"
	"github.com/asymmetric-effort/convocate/internal/middleware"
)

// PutRequest carries the tokens a user is enrolling. Either field may be
// omitted to leave the stored one untouched.
type PutRequest struct {
	OAuthToken  string `json:"oauthToken,omitempty"`
	GitHubToken string `json:"githubToken,omitempty"`
}

// Register wires the enrollment routes.
//
// These are gated on authentication but not on any agent role: enrolling your
// own subscription token is not an administrative act, and a user who cannot
// enroll cannot run an agent at all.
func Register(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/enroll", middleware.Chain(http.HandlerFunc(getStatus), middleware.Auth))
	mux.Handle("PUT /api/v1/enroll", middleware.Chain(http.HandlerFunc(put), middleware.Auth))
	mux.Handle("DELETE /api/v1/enroll", middleware.Chain(http.HandlerFunc(del), middleware.Auth))
}

// callerToken returns the OpenBao token the request authenticated with, so the
// write happens as the user rather than through a privileged service token.
func callerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") && len(auth) > 7 {
		return auth[7:]
	}
	return r.URL.Query().Get("token")
}

// caller resolves the authenticated identity and its OpenBao token. The auth
// middleware has already rejected anything unauthenticated, so a missing
// principal here is a wiring bug rather than a user error.
func caller(w http.ResponseWriter, r *http.Request) (owner, token string, ok bool) {
	p, found := httputil.PrincipalFromContext(r.Context())
	if !found || p == nil || p.Username == "" {
		httputil.WriteError(w, http.StatusUnauthorized, "unauthorized", "no authenticated identity")
		return "", "", false
	}
	tok := callerToken(r)
	if tok == "" {
		httputil.WriteError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return "", "", false
	}
	return p.Username, tok, true
}

func getStatus(w http.ResponseWriter, r *http.Request) {
	owner, token, ok := caller(w, r)
	if !ok {
		return
	}
	status, err := GetStatus(token, owner)
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "enroll_failed", err.Error())
		return
	}
	httputil.WriteJSON(w, http.StatusOK, status)
}

func put(w http.ResponseWriter, r *http.Request) {
	owner, token, ok := caller(w, r)
	if !ok {
		return
	}
	var req PutRequest
	if err := httputil.ReadJSON(r, &req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "validation_failed", "invalid request body")
		return
	}
	status, err := Put(token, owner, req.OAuthToken, req.GitHubToken)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "enroll_failed", err.Error())
		return
	}
	httputil.WriteJSON(w, http.StatusOK, status)
}

func del(w http.ResponseWriter, r *http.Request) {
	owner, token, ok := caller(w, r)
	if !ok {
		return
	}
	if err := Delete(token, owner); err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "enroll_failed", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
