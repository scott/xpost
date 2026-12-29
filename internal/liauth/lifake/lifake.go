// Package lifake is a local stand-in for LinkedIn's OAuth, OpenID userinfo,
// image upload, document upload and create-post endpoints. It never contacts
// LinkedIn. Tokens it mints are random strings prefixed "fake-li-".
package lifake

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Deny as AutoApprove makes the fake answer access_denied.
const Deny = "-deny-"

// Member is one invented person the fake can sign in as.
type Member struct {
	Sub     string
	Name    string
	Picture string
}

// Server is the fake provider.
type Server struct {
	ClientID     string
	ClientSecret string
	Members      map[string]Member // sign-in key, for example "alex"
	AutoApprove  string            // member key, or Deny
	AccessTTL    time.Duration     // default 60 days
	Now          func() time.Time
	// RequireVersion, when set, rejects /rest/ calls without this Linkedin-Version.
	RequireVersion string

	mu      sync.Mutex
	codes   map[string]codeGrant
	access  map[string]grant
	uploads map[string]*Upload
	posts   []Post
	faults  []Fault
	next    int64

	TokenCalls, UserInfoCalls, PostCalls, ImageCalls, DocCalls int
	LastPostHeaders                                            http.Header
	LastAuthorize                                              url.Values
}

type codeGrant struct {
	redirect, member, scope string
	exp                     time.Time
}

type grant struct {
	member string
	exp    time.Time
}

// Upload is one initialized image or document.
type Upload struct {
	URN   string `json:"urn"`
	Kind  string `json:"kind"` // image or document
	MIME  string `json:"mime"`
	Bytes int    `json:"bytes"`
	Done  bool   `json:"done"`
}

// Post is one created post.
type Post struct {
	URN        string         `json:"urn"`
	Author     string         `json:"author"`
	Commentary string         `json:"commentary"`
	Visibility string         `json:"visibility"`
	Content    map[string]any `json:"content,omitempty"`
	Version    string         `json:"version"`
	Restli     string         `json:"restli"`
}

// FaultKind is what the fake does with one /rest/posts call.
type FaultKind int

const (
	// Status answers with Fault.Status and Fault.Body. Nothing is created.
	Status FaultKind = iota + 1
	// Drop closes the connection without a reply, after creating the post
	// when Fault.Create is set.
	Drop
	// Hang waits until the request context ends.
	Hang
)

// Fault is a queued behaviour for the next create-post call.
type Fault struct {
	Kind   FaultKind
	Status int
	Body   string
	Create bool
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) init() {
	if s.codes != nil {
		return
	}
	s.codes = map[string]codeGrant{}
	s.access = map[string]grant{}
	s.uploads = map[string]*Upload{}
	s.next = 6844785523593134080
	if s.AccessTTL == 0 {
		s.AccessTTL = 60 * 24 * time.Hour
	}
	if s.RequireVersion == "" {
		s.RequireVersion = "202610"
	}
}

func token(prefix string) string {
	b := make([]byte, 18)
	rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// Handler serves the fake LinkedIn routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/v2/authorization", s.authorize)
	mux.HandleFunc("POST /oauth/v2/authorization", s.authorize)
	mux.HandleFunc("POST /oauth/v2/accessToken", s.token)
	mux.HandleFunc("GET /v2/userinfo", s.userinfo)
	mux.HandleFunc("POST /rest/images", s.initImage)
	mux.HandleFunc("POST /rest/documents", s.initDocument)
	mux.HandleFunc("PUT /fake/upload/{id}", s.putUpload)
	mux.HandleFunc("POST /rest/posts", s.createPost)
	mux.HandleFunc("GET /_fake/posts", s.listPosts)
	mux.HandleFunc("POST /_fake/fault", s.faultForm)
	return mux
}

// Queue appends create-post faults.
func (s *Server) Queue(f ...Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	s.faults = append(s.faults, f...)
}

// PostCount is the number of create-post calls, including ones that failed.
func (s *Server) PostCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.PostCalls
}

// Posts returns created posts, oldest first.
func (s *Server) Posts() []Post {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Post(nil), s.posts...)
}

// UploadByURN returns an upload, if the bytes arrived.
func (s *Server) UploadByURN(urn string) (Upload, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.uploads {
		if u.URN == urn {
			return *u, true
		}
	}
	return Upload{}, false
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.init()
	s.mu.Unlock()
	if r.Method == http.MethodGet && s.AutoApprove == "" {
		q := r.URL.Query()
		s.mu.Lock()
		s.LastAuthorize = q
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><body><form method="post"><input type="hidden" name="state" value="%s"><input type="hidden" name="redirect_uri" value="%s"><input type="hidden" name="client_id" value="%s"><label>Member <input name="member" value="alex"></label><button>Allow</button></form></body></html>`,
			htmlEsc(q.Get("state")), htmlEsc(q.Get("redirect_uri")), htmlEsc(q.Get("client_id")))
		return
	}
	member := s.AutoApprove
	if r.Method == http.MethodPost {
		r.ParseForm()
		member = r.FormValue("member")
	}
	q := r.URL.Query()
	if r.Method == http.MethodPost {
		q = r.Form
	}
	s.mu.Lock()
	s.LastAuthorize = q
	redir := q.Get("redirect_uri")
	state := q.Get("state")
	if member == Deny {
		s.mu.Unlock()
		http.Redirect(w, r, redir+"?error=access_denied&state="+url.QueryEscape(state), http.StatusFound)
		return
	}
	m, ok := s.Members[member]
	if !ok || q.Get("client_id") != s.ClientID || q.Get("response_type") != "code" {
		s.mu.Unlock()
		http.Error(w, "bad authorize", http.StatusBadRequest)
		return
	}
	code := token("code-")
	s.codes[code] = codeGrant{redirect: redir, member: member, scope: q.Get("scope"), exp: s.now().Add(30 * time.Minute)}
	_ = m
	s.mu.Unlock()
	sep := "?"
	if strings.Contains(redir, "?") {
		sep = "&"
	}
	http.Redirect(w, r, redir+sep+"code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), http.StatusFound)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	s.TokenCalls++
	if r.FormValue("client_id") != s.ClientID || (s.ClientSecret != "" && r.FormValue("client_secret") != s.ClientSecret) {
		writeErr(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	var member string
	switch r.FormValue("grant_type") {
	case "authorization_code":
		g, ok := s.codes[r.FormValue("code")]
		if !ok || g.redirect != r.FormValue("redirect_uri") || !g.exp.After(s.now()) {
			writeErr(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		delete(s.codes, r.FormValue("code"))
		member = g.member
	default:
		writeErr(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	access := token("fake-li-")
	s.access[access] = grant{member: member, exp: s.now().Add(s.AccessTTL)}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"access_token": access,
		"expires_in":   int(s.AccessTTL / time.Second),
		"token_type":   "Bearer",
		"scope":        "openid profile w_member_social",
	})
}

func (s *Server) userinfo(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	s.UserInfoCalls++
	g, ok := s.bearer(r)
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	m := s.Members[g.member]
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"sub": m.Sub, "name": m.Name, "picture": m.Picture})
}

func (s *Server) bearer(r *http.Request) (grant, bool) {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok {
		return grant{}, false
	}
	g, ok := s.access[tok]
	if !ok || !g.exp.After(s.now()) {
		return grant{}, false
	}
	return g, true
}

func (s *Server) restHeadersOK(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Linkedin-Version") == "" || r.Header.Get("X-Restli-Protocol-Version") != "2.0.0" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "missing version header", "code": "MISSING_VERSION"})
		return false
	}
	if s.RequireVersion != "" && r.Header.Get("Linkedin-Version") != s.RequireVersion {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "unexpected version", "code": "BAD_VERSION"})
		return false
	}
	return true
}

func (s *Server) initImage(w http.ResponseWriter, r *http.Request) {
	s.initKind(w, r, "image")
}

func (s *Server) initDocument(w http.ResponseWriter, r *http.Request) {
	s.initKind(w, r, "document")
}

func (s *Server) initKind(w http.ResponseWriter, r *http.Request, kind string) {
	if r.URL.Query().Get("action") != "initializeUpload" {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if kind == "image" {
		s.ImageCalls++
	} else {
		s.DocCalls++
	}
	if _, ok := s.bearer(r); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !s.restHeadersOK(w, r) {
		return
	}
	id := token("up-")
	urn := "urn:li:" + kind + ":" + strings.TrimPrefix(id, "up-")
	s.uploads[id] = &Upload{URN: urn, Kind: kind}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	uploadURL := scheme + "://" + r.Host + "/fake/upload/" + id
	key := kind
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"value": map[string]any{"uploadUrl": uploadURL, key: urn}})
}

func (s *Server) putUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	b, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	u, ok := s.uploads[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.bearer(r); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	u.Bytes = len(b)
	u.MIME = r.Header.Get("Content-Type")
	u.Done = true
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) createPost(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	s.mu.Lock()
	s.init()
	s.PostCalls++
	s.LastPostHeaders = r.Header.Clone()
	if _, ok := s.bearer(r); !ok {
		s.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !s.restHeadersOK(w, r) {
		s.mu.Unlock()
		return
	}
	var fault Fault
	if len(s.faults) > 0 {
		fault = s.faults[0]
		s.faults = s.faults[1:]
	}
	var in struct {
		Author     string         `json:"author"`
		Commentary string         `json:"commentary"`
		Visibility string         `json:"visibility"`
		Content    map[string]any `json:"content"`
		Lifecycle  string         `json:"lifecycleState"`
		Dist       map[string]any `json:"distribution"`
	}
	json.Unmarshal(body, &in)
	urn := fmt.Sprintf("urn:li:share:%d", s.next)
	s.next++
	p := Post{URN: urn, Author: in.Author, Commentary: in.Commentary, Visibility: in.Visibility, Content: in.Content,
		Version: r.Header.Get("Linkedin-Version"), Restli: r.Header.Get("X-Restli-Protocol-Version")}
	switch fault.Kind {
	case Status:
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(fault.Status)
		if fault.Body != "" {
			w.Write([]byte(fault.Body))
		} else {
			fmt.Fprintf(w, `{"message":"refused","status":%d}`, fault.Status)
		}
		return
	case Drop:
		if fault.Create {
			s.posts = append(s.posts, p)
		}
		s.mu.Unlock()
		hj, ok := w.(http.Hijacker)
		if !ok {
			panic(http.ErrAbortHandler)
		}
		c, _, err := hj.Hijack()
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		c.Close()
		return
	case Hang:
		s.mu.Unlock()
		<-r.Context().Done()
		return
	}
	if in.Lifecycle != "PUBLISHED" || in.Author == "" {
		s.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "missing field", "code": "MISSING_FIELD"})
		return
	}
	s.posts = append(s.posts, p)
	s.mu.Unlock()
	w.Header().Set("x-restli-id", urn)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(`{}`))
}

func (s *Server) listPosts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"posts": s.Posts()})
}

func (s *Server) faultForm(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	f := Fault{}
	switch r.FormValue("kind") {
	case "status":
		f.Kind = Status
		fmt.Sscanf(r.FormValue("status"), "%d", &f.Status)
		f.Body = r.FormValue("body")
	case "drop":
		f.Kind = Drop
		f.Create = r.FormValue("create") == "1"
	case "hang":
		f.Kind = Hang
	default:
		http.Error(w, "bad kind", http.StatusBadRequest)
		return
	}
	s.Queue(f)
	w.WriteHeader(http.StatusNoContent)
}

func writeErr(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func htmlEsc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
