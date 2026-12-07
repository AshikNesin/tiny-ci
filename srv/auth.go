package srv

// Auth: cookie-session UI auth for the dashboard (release-hub's shape).
// The session token is stored hashed so a leaked DB does not leak
// sessions. Bearer auth exists only for the agent join + agent WebSocket.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	sessionCookie = "tci_session"
	sessionTTL    = 30 * 24 * time.Hour
)

// hashToken returns the hex sha256 of a raw secret.
func hashToken(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("%x", h)
}

func randomToken(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s_%x", prefix, b), nil
}

// checkPassword checks a password against the admin password under the
// guessing throttle. throttled > 0 means the client must wait that long and
// the password was not checked (answer with writeThrottled).
func (s *Server) checkPassword(r *http.Request, password string) (ok bool, throttled time.Duration) {
	key := clientKey(r)
	if allowed, wait := s.loginLimiter.allow(key); !allowed {
		return false, wait
	}
	if s.validPassword(password) {
		return true, 0
	}
	s.loginLimiter.fail(key)
	return false, 0
}

func writeThrottled(w http.ResponseWriter, wait time.Duration) {
	secs := int(wait.Seconds()) + 1
	w.Header().Set("Retry-After", fmt.Sprint(secs))
	writeEnvelopeErr(w, http.StatusTooManyRequests, "RATE_LIMITED",
		fmt.Sprintf("Too many wrong passwords. Try again in %ds.", secs))
}

// validPassword checks the single admin password stored in config.
func (s *Server) validPassword(password string) bool {
	hash, err := dbgen.New(s.DB).GetConfig(context.Background(), "admin_password_hash")
	if err != nil || hash == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (s *Server) setupNeeded() bool {
	hash, err := dbgen.New(s.DB).GetConfig(context.Background(), "admin_password_hash")
	return err != nil || hash == ""
}

func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	sess, err := dbgen.New(s.DB).SessionByHash(r.Context(), dbgen.SessionByHashParams{
		TokenHash: hashToken(c.Value), ExpiresAt: time.Now(),
	})
	if err != nil {
		return false
	}
	return time.Now().Before(sess.ExpiresAt)
}

func (s *Server) setSession(w http.ResponseWriter, r *http.Request) error {
	token, err := randomToken("sess")
	if err != nil {
		return err
	}
	q := dbgen.New(s.DB)
	now := time.Now()
	if err := q.CreateSession(r.Context(), dbgen.CreateSessionParams{
		TokenHash: hashToken(token), CreatedAt: now, ExpiresAt: now.Add(sessionTTL),
	}); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(s.baseURL, "https://"),
		MaxAge:   int(sessionTTL.Seconds()),
	})
	return nil
}

func (s *Server) clearSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		_ = dbgen.New(s.DB).DeleteSession(r.Context(), hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.baseURL, "https://"),
	})
}

// audit records a settings change (SEC-4).
func (s *Server) audit(ctx context.Context, actor, action, detail string) {
	_ = dbgen.New(s.DB).InsertAudit(ctx, dbgen.InsertAuditParams{Actor: actor, Action: action, Detail: detail})
}
