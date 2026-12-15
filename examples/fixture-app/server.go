package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed templates/*.html
var templateFS embed.FS

// sessionCookie names the cookie that holds a signed-in user's session.
const sessionCookie = "fixture_session"

// Config is what the app is set up with.
type Config struct {
	// Token is the API write token; empty refuses every write.
	Token string
	// Passwords maps user names to passwords; a user with an empty
	// password cannot sign in.
	Passwords map[string]string
	// Disabled names the users whose accounts are disabled.
	Disabled map[string]bool
	// ReadyAt is when /api/health starts answering ok.
	ReadyAt time.Time
	// Logger logs each request; nil discards.
	Logger *log.Logger
	// Now is the time for readiness; nil is time.Now.
	Now func() time.Time
}

// App serves the pages and the API.
type App struct {
	cfg      Config
	store    *Store
	pages    *template.Template
	mux      *http.ServeMux
	mu       sync.Mutex
	sessions map[string]string
}

// NewApp returns the app over store.
func NewApp(store *Store, cfg Config) (*App, error) {
	pages, err := template.ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	if cfg.Logger == nil {
		cfg.Logger = log.New(io.Discard, "", 0)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	a := &App{cfg: cfg, store: store, pages: pages, mux: http.NewServeMux(), sessions: map[string]string{}}
	a.mux.HandleFunc("GET /api/health", a.health)
	a.mux.HandleFunc("GET /api/deployments", a.listDeployments)
	a.mux.HandleFunc("POST /api/deployments", a.createDeployment)
	a.mux.HandleFunc("GET /api/whoami", a.whoami)
	a.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/deployments", http.StatusSeeOther)
	})
	a.mux.HandleFunc("GET /login", a.loginPage)
	a.mux.HandleFunc("POST /login", a.login)
	a.mux.HandleFunc("POST /logout", a.logout)
	a.mux.HandleFunc("GET /deployments", a.signedIn(a.deploymentsPage))
	a.mux.HandleFunc("GET /deployments/new", a.signedIn(a.newDeploymentPage))
	a.mux.HandleFunc("POST /deployments/new", a.signedIn(a.newDeployment))
	return a, nil
}

// ServeHTTP serves r, logging it.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	a.mux.ServeHTTP(rec, r)
	a.cfg.Logger.Printf("%s %s %d", r.Method, r.URL.Path, rec.status)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (a *App) health(w http.ResponseWriter, _ *http.Request) {
	if a.cfg.Now().Before(a.cfg.ReadyAt) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *App) listDeployments(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.store.List())
}

// whoami answers who the request's session cookie signs in: the user,
// or 401 without a session. It lets an HTTP client check a cookie
// session without reading HTML.
func (a *App) whoami(w http.ResponseWriter, r *http.Request) {
	u := a.user(r)
	if u == "" {
		writeError(w, http.StatusUnauthorized, "Sign in first")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"user": u})
}

// authorized reports whether r carries the write token.
func (a *App) authorized(r *http.Request) bool {
	given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && a.cfg.Token != "" && subtle.ConstantTimeCompare([]byte(given), []byte(a.cfg.Token)) == 1
}

func (a *App) createDeployment(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "A valid bearer token is required")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "The body must be a JSON object with a name")
		return
	}
	d, err := a.store.Create(strings.TrimSpace(body.Name))
	if err != nil {
		status, msg := createError(err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// createError is the status and message for a failed create.
func createError(err error) (int, string) {
	switch {
	case errors.Is(err, ErrName):
		return http.StatusBadRequest, "Name must be 1 to 64 characters"
	case errors.Is(err, ErrDuplicate):
		return http.StatusConflict, "A deployment with that name already exists"
	case errors.Is(err, ErrQuota):
		return http.StatusTooManyRequests, "Deployment limit reached"
	default:
		return http.StatusInternalServerError, "The deployment could not be saved"
	}
}

// page is what every template gets.
type page struct {
	Title       string
	User        string
	Error       string
	Name        string
	Deployments []Deployment
}

func (a *App) render(w http.ResponseWriter, status int, name string, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.pages.ExecuteTemplate(w, name, p); err != nil {
		a.cfg.Logger.Printf("rendering %s: %v", name, err)
	}
}

// user is the signed-in user of r, or "".
func (a *App) user(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[c.Value]
}

func (a *App) signedIn(h func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := a.user(r)
		if u == "" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h(w, r, u)
	}
}

func (a *App) loginPage(w http.ResponseWriter, _ *http.Request) {
	a.render(w, http.StatusOK, "login.html", page{Title: "Sign in"})
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	name, password := r.PostFormValue("username"), r.PostFormValue("password")
	want, known := a.cfg.Passwords[name]
	if !known || want == "" || subtle.ConstantTimeCompare([]byte(password), []byte(want)) != 1 {
		a.render(w, http.StatusUnauthorized, "login.html", page{Title: "Sign in", Error: "Invalid username or password", Name: name})
		return
	}
	if a.cfg.Disabled[name] {
		a.render(w, http.StatusForbidden, "login.html", page{Title: "Sign in", Error: "Account disabled", Name: name})
		return
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		http.Error(w, "could not start a session", http.StatusInternalServerError)
		return
	}
	session := hex.EncodeToString(id)
	a.mu.Lock()
	a.sessions[session] = name
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: session, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/deployments", http.StatusSeeOther)
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) deploymentsPage(w http.ResponseWriter, _ *http.Request, user string) {
	a.render(w, http.StatusOK, "deployments.html", page{Title: "Deployments", User: user, Deployments: a.store.List()})
}

func (a *App) newDeploymentPage(w http.ResponseWriter, _ *http.Request, user string) {
	a.render(w, http.StatusOK, "new.html", page{Title: "New deployment", User: user})
}

func (a *App) newDeployment(w http.ResponseWriter, r *http.Request, user string) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if _, err := a.store.Create(name); err != nil {
		status, msg := createError(err)
		a.render(w, status, "new.html", page{Title: "New deployment", User: user, Error: msg, Name: name})
		return
	}
	http.Redirect(w, r, "/deployments", http.StatusSeeOther)
}
