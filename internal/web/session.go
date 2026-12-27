package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	cookieName  = "session"
	sessionLife = 365 * 24 * time.Hour
)

// sessionKey is what the database stores for a session. It hides the token
// from anyone reading the database, and changing the password ends all
// sessions.
func (s *server) sessionKey(token string) string {
	sum := sha256.Sum256([]byte(token + "\x00" + s.password))
	return hex.EncodeToString(sum[:])
}

func (s *server) passwordOK(given string) bool {
	got, want := sha256.Sum256([]byte(given)), sha256.Sum256([]byte(s.password))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// auth lets requests with a session cookie or HTTP basic auth through.
func (s *server) auth(next http.Handler) http.Handler {
	if s.password == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			ok, err := s.store.SessionValid(r.Context(), s.sessionKey(c.Value), time.Now())
			if err != nil {
				fail(w, err)
				return
			}
			if ok {
				next.ServeHTTP(w, r)
				return
			}
		}
		if _, given, ok := r.BasicAuth(); ok && s.passwordOK(given) { // any user name
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path != "/feed.atom" {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		if r.URL.Path == "/feed.atom" {
			w.Header().Set("WWW-Authenticate", `Basic realm="RSS reader"`)
		}
		http.Error(w, "password required", http.StatusUnauthorized)
	})
}

// localPath returns next if it is a path on this site, or "/".
func localPath(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(next, "/") ||
		strings.HasPrefix(next, "//") || strings.Contains(next, `\`) {
		return "/"
	}
	return next
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	next := localPath(r.FormValue("next"))
	if s.password == "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "login", map[string]any{"Next": next})
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	next := localPath(r.FormValue("next"))
	if !s.passwordOK(r.FormValue("password")) {
		select { // slow down guessing
		case <-time.After(time.Second):
		case <-r.Context().Done():
			return
		}
		s.render(w, r, http.StatusUnauthorized, "login", map[string]any{"Next": next, "Problem": "That password is not right."})
		return
	}
	token, now := rand.Text(), time.Now()
	if err := s.store.AddSession(r.Context(), s.sessionKey(token), now, now.Add(sessionLife)); err != nil {
		fail(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", MaxAge: int(sessionLife.Seconds()),
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		if err := s.store.DeleteSession(r.Context(), s.sessionKey(c.Value)); err != nil {
			fail(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent) // app.js clears the device and leaves
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}
