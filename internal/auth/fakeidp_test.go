package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"changedetection/internal/store"

	"github.com/go-jose/go-jose/v4"
)

const (
	idpClientID     = "monitor"
	idpClientSecret = "secret"
	idpSubject      = "user-ann"
	idpEmail        = "ann@example.com"
)

// fakeIDP is an OpenID Connect server for tests. It signs real ID tokens and checks the client's secret and PKCE.
type fakeIDP struct {
	t   *testing.T
	srv *httptest.Server
	key *rsa.PrivateKey

	// verified is the email_verified it sends. emailInUserinfoOnly leaves the email out of the ID token, as Authelia
	// does. nonce, when set, replaces the login's nonce in the ID token.
	verified            bool
	emailInUserinfoOnly bool
	nonce               string

	mu    sync.Mutex
	codes map[string]pendingLogin
}

type pendingLogin struct{ nonce, challenge string }

func newFakeIDP(t *testing.T) *fakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIDP{t: t, key: key, verified: true, codes: map[string]pendingLogin{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		f.writeJSON(w, map[string]any{
			"issuer":                                f.srv.URL,
			"authorization_endpoint":                f.srv.URL + "/authorize",
			"token_endpoint":                        f.srv.URL + "/token",
			"jwks_uri":                              f.srv.URL + "/jwks",
			"userinfo_endpoint":                     f.srv.URL + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		f.writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: "k1", Algorithm: string(jose.RS256), Use: "sig"},
		}})
	})
	mux.HandleFunc("POST /token", f.token)
	mux.HandleFunc("GET /userinfo", f.userinfo)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIDP) authenticator(t *testing.T, st *store.Store) *Authenticator {
	t.Helper()
	return New(Config{
		Mode:         ModeOIDC,
		PublicURL:    mustURL(t, "https://monitor.example.com"),
		AdminEmails:  []string{"admin@example.com"},
		Issuer:       f.srv.URL,
		ClientID:     idpClientID,
		ClientSecret: idpClientSecret,
	}, st.Q(), f.srv.Client(), func() time.Time { return t0 }, testLogger(t))
}

// finish logs in through a, the way a browser does. It follows StartLogin's URL, where the server approves at once,
// and brings the answer back to FinishLogin. tamper may change the answer first.
func (f *fakeIDP) finish(
	t *testing.T,
	a *Authenticator,
	next string,
	tamper func(*url.Values),
) (*http.Cookie, string, error) {
	t.Helper()
	authURL, loginCookie, err := a.StartLogin(t.Context(), next)
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != idpClientID || q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != "https://monitor.example.com/auth/callback" ||
		!strings.Contains(q.Get("scope"), "openid") || !strings.Contains(q.Get("scope"), "email") {
		t.Fatalf("the login URL asks for %v, want this client, PKCE, the callback and the openid and email scopes", q)
	}
	code := randomToken()
	f.mu.Lock()
	f.codes[code] = pendingLogin{nonce: q.Get("nonce"), challenge: q.Get("code_challenge")}
	f.mu.Unlock()
	answer := url.Values{"code": {code}, "state": {q.Get("state")}}
	tamper(&answer)
	r := httptest.NewRequest(http.MethodGet, "/auth/callback?"+answer.Encode(), nil)
	r.AddCookie(loginCookie)
	return a.FinishLogin(r)
}

// login is finish without tampering, and fails the test if the login fails.
func (f *fakeIDP) login(t *testing.T, a *Authenticator, next string) (*http.Cookie, string) {
	t.Helper()
	session, back, err := f.finish(t, a, next, func(*url.Values) {})
	if err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	return session, back
}

func (f *fakeIDP) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != idpClientID || secret != idpClientSecret {
		f.oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	f.mu.Lock()
	login, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code"))
	f.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || r.PostForm.Get("grant_type") != "authorization_code" ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != login.challenge {
		f.oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	nonce := login.nonce
	if f.nonce != "" {
		nonce = f.nonce
	}
	now := time.Now()
	claims := map[string]any{
		"iss": f.srv.URL, "sub": idpSubject, "aud": idpClientID, "nonce": nonce,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	}
	if !f.emailInUserinfoOnly {
		claims["email"], claims["email_verified"] = idpEmail, f.verified
	}
	f.writeJSON(w, map[string]any{
		"access_token": "access-" + r.PostForm.Get("code"), "token_type": "Bearer", "expires_in": 3600,
		"id_token": f.sign(claims),
	})
}

func (f *fakeIDP) userinfo(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer access-") {
		http.Error(w, "no token", http.StatusUnauthorized)
		return
	}
	f.writeJSON(w, map[string]any{"sub": idpSubject, "email": idpEmail, "email_verified": f.verified})
}

func (f *fakeIDP) sign(claims map[string]any) string {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: f.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"),
	)
	if err != nil {
		f.t.Error(err)
		return ""
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		f.t.Error(err)
		return ""
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		f.t.Error(err)
		return ""
	}
	raw, err := jws.CompactSerialize()
	if err != nil {
		f.t.Error(err)
	}
	return raw
}

func (f *fakeIDP) oauthError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	f.writeJSON(w, map[string]string{"error": code})
}

func (f *fakeIDP) writeJSON(w http.ResponseWriter, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		f.t.Error(err)
	}
}
