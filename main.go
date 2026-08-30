package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	readability "codeberg.org/readeck/go-readability/v2"
	"golang.org/x/crypto/bcrypt"
	xhtml "golang.org/x/net/html"
)

const (
	ownerHeader   = "X-OpenHost-Is-Owner"
	sessionCookie = "gemtext_session"
	maxPageBytes  = 5 << 20
	maxFormBytes  = 12 << 20
)

//go:embed templates/*.html static/*
var assets embed.FS

type app struct {
	dataDir  string
	docsDir  string
	openhost bool
	tmpl     *template.Template
	client   *http.Client

	storeMu    sync.RWMutex
	sessionsMu sync.Mutex
	sessions   map[string]time.Time
}

type ownerConfig struct {
	PasswordHash string `json:"password_hash"`
}

type pageData struct {
	PageTitle  string
	Documents  []document
	Document   *document
	Rendered   template.HTML
	ViewHTML   bool
	ShowLogout bool
	Error      string
}

type importedPage struct {
	Title   string
	URL     string
	Format  string
	Source  string
	Gemtext string
}

func main() {
	a, err := newApp()
	if err != nil {
		log.Fatal(err)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("gemtext-converter listening on :%s, data=%s", port, a.dataDir)
	server := &http.Server{
		Addr:              ":" + port,
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}

func newApp() (*app, error) {
	dataDir := os.Getenv("OPENHOST_APP_DATA_DIR")
	openhost := dataDir != ""
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = "data"
	}
	docsDir := filepath.Join(dataDir, "documents")
	if err := os.MkdirAll(docsDir, 0o700); err != nil {
		return nil, err
	}
	tmpl, err := template.New("pages").Funcs(template.FuncMap{
		"date": func(value time.Time) string { return value.Format("2006-01-02 15:04") },
	}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &app{
		dataDir:  dataDir,
		docsDir:  docsDir,
		openhost: openhost,
		tmpl:     tmpl,
		client:   &http.Client{Timeout: 20 * time.Second},
		sessions: make(map[string]time.Time),
	}, nil
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	staticFiles, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err)
	}
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFiles))))
	mux.HandleFunc("/healthz", a.handleHealth)
	mux.HandleFunc("/setup", a.handleSetup)
	mux.HandleFunc("/login", a.handleLogin)
	mux.HandleFunc("/logout", a.handleLogout)
	mux.HandleFunc("/p/", a.handlePublic)
	mux.HandleFunc("/convert", a.ownerOnly(a.handleConvert))
	mux.HandleFunc("/save", a.ownerOnly(a.handleSave))
	mux.HandleFunc("/documents/", a.ownerOnly(a.handleDocument))
	mux.HandleFunc("/", a.ownerOnly(a.handleHome))
	return withLogging(mux)
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s in %s", r.Method, r.URL.Path, time.Since(started))
	})
}

func (a *app) ownerOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.openhost {
			if !strings.EqualFold(r.Header.Get(ownerHeader), "true") {
				http.Error(w, "owner authentication required", http.StatusForbidden)
				return
			}
			next(w, r)
			return
		}
		if !a.ownerExists() {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		if !a.hasSession(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (a *app) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"status":"ok"}`)
}

func (a *app) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	docs, err := a.listDocuments()
	if err != nil {
		a.renderError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.render(w, http.StatusOK, "home", pageData{
		PageTitle: "Gemtext converter", Documents: docs, ShowLogout: !a.openhost,
	})
}

func (a *app) handleConvert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if err := parseForm(w, r); err != nil {
		a.renderError(w, http.StatusBadRequest, err.Error())
		return
	}

	var doc document
	switch r.FormValue("mode") {
	case "url":
		page, err := a.fetchPage(r.Context(), strings.TrimSpace(r.FormValue("url")))
		if err != nil {
			a.renderError(w, http.StatusBadRequest, err.Error())
			return
		}
		doc = document{
			Title: page.Title, SourceURL: page.URL, SourceFormat: page.Format,
			Source: page.Source, Gemtext: page.Gemtext,
		}
	case "text":
		title := strings.TrimSpace(r.FormValue("title"))
		if title == "" {
			title = "Untitled"
		}
		source := r.FormValue("source")
		format := r.FormValue("format")
		var base *url.URL
		if reference := strings.TrimSpace(r.FormValue("source_url")); reference != "" {
			base, _ = url.Parse(reference)
		}
		gemtext, err := convertText(format, source, base)
		if err != nil {
			a.renderError(w, http.StatusBadRequest, err.Error())
			return
		}
		doc = document{
			Title: title, SourceURL: strings.TrimSpace(r.FormValue("source_url")),
			SourceFormat: format, Source: source, Gemtext: gemtext,
		}
	default:
		a.renderError(w, http.StatusBadRequest, "choose a conversion type")
		return
	}
	a.render(w, http.StatusOK, "editor", pageData{
		PageTitle: "Review conversion", Document: &doc, Rendered: gemtextToHTML(doc.Gemtext),
	})
}

func (a *app) handleSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if err := parseForm(w, r); err != nil {
		a.renderError(w, http.StatusBadRequest, err.Error())
		return
	}

	id := strings.TrimSpace(r.FormValue("id"))
	var doc document
	now := time.Now().UTC()
	if id != "" {
		existing, err := a.loadDocument(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		doc = existing
	} else {
		doc.CreatedAt = now
	}
	doc.Title = strings.TrimSpace(r.FormValue("title"))
	if doc.Title == "" {
		doc.Title = "Untitled"
	}
	doc.SourceURL = strings.TrimSpace(r.FormValue("source_url"))
	doc.SourceFormat = strings.TrimSpace(r.FormValue("source_format"))
	doc.Source = normalizeNewlines(r.FormValue("source"))
	doc.Gemtext = normalizeNewlines(r.FormValue("gemtext"))
	doc.Public = r.FormValue("public") == "on"
	doc.UpdatedAt = now
	if err := a.saveDocument(&doc); err != nil {
		a.renderError(w, http.StatusInternalServerError, err.Error())
		return
	}
	http.Redirect(w, r, "/documents/"+doc.ID, http.StatusSeeOther)
}

func (a *app) handleDocument(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/documents/"), "/")
	parts := strings.Split(path, "/")
	if len(parts) == 2 && parts[1] == "delete" {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if err := a.deleteDocument(parts[0]); err != nil {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if len(parts) != 1 || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	doc, err := a.loadDocument(parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a.render(w, http.StatusOK, "editor", pageData{
		PageTitle: doc.Title, Document: &doc, Rendered: gemtextToHTML(doc.Gemtext),
	})
}

func (a *app) handlePublic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/p/"), "/")
	raw := strings.HasSuffix(name, ".gmi")
	id := strings.TrimSuffix(name, ".gmi")
	doc, err := a.loadDocument(id)
	if err != nil || !doc.Public {
		http.NotFound(w, r)
		return
	}
	if raw {
		w.Header().Set("Content-Type", "text/gemini; charset=utf-8")
		io.WriteString(w, doc.Gemtext)
		return
	}
	viewHTML := r.URL.Query().Get("view") == "html"
	a.render(w, http.StatusOK, "public", pageData{
		PageTitle: doc.Title, Document: &doc, Rendered: gemtextToHTML(doc.Gemtext), ViewHTML: viewHTML,
	})
}

func (a *app) handleSetup(w http.ResponseWriter, r *http.Request) {
	if a.openhost {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if a.ownerExists() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodGet {
		a.render(w, http.StatusOK, "setup", pageData{PageTitle: "Set owner password"})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	if err := parseForm(w, r); err != nil {
		a.renderError(w, http.StatusBadRequest, err.Error())
		return
	}
	password := r.FormValue("password")
	if len(password) < 8 {
		a.renderError(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	if password != r.FormValue("confirm") {
		a.renderError(w, http.StatusBadRequest, "passwords do not match")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		a.renderError(w, http.StatusInternalServerError, err.Error())
		return
	}
	data, err := json.Marshal(ownerConfig{PasswordHash: string(hash)})
	if err != nil {
		a.renderError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(a.ownerPath(), data, 0o600); err != nil {
		a.renderError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.startSession(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) handleLogin(w http.ResponseWriter, r *http.Request) {
	if a.openhost {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !a.ownerExists() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodGet {
		a.render(w, http.StatusOK, "login", pageData{PageTitle: "Sign in"})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	if err := parseForm(w, r); err != nil {
		a.renderError(w, http.StatusBadRequest, err.Error())
		return
	}
	config, err := a.readOwner()
	if err != nil || bcrypt.CompareHashAndPassword([]byte(config.PasswordHash), []byte(r.FormValue("password"))) != nil {
		a.render(w, http.StatusUnauthorized, "login", pageData{PageTitle: "Sign in", Error: "incorrect password"})
		return
	}
	a.startSession(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		a.sessionsMu.Lock()
		delete(a.sessions, cookie.Value)
		a.sessionsMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *app) fetchPage(ctx context.Context, rawURL string) (importedPage, error) {
	var result importedPage
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return result, errors.New("enter a valid http or https URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("User-Agent", "gemtext-converter/1.0")
	response, err := a.client.Do(req)
	if err != nil {
		return result, fmt.Errorf("fetch page: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return result, fmt.Errorf("page returned %s", response.Status)
	}
	body, err := readLimited(response.Body, maxPageBytes)
	if err != nil {
		return result, err
	}
	finalURL := response.Request.URL
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	mediaType = strings.ToLower(mediaType)

	if mediaType == "text/markdown" || mediaType == "text/x-markdown" || (mediaType == "text/plain" && strings.HasSuffix(strings.ToLower(finalURL.Path), ".md")) {
		text := string(body)
		gemtext, err := markdownToGemtext(text, finalURL)
		return importedPage{Title: titleFromURL(finalURL), URL: finalURL.String(), Format: "markdown", Source: text, Gemtext: gemtext}, err
	}
	if mediaType == "text/plain" {
		text := string(body)
		gemtext, err := convertText("plain", text, finalURL)
		return importedPage{Title: titleFromURL(finalURL), URL: finalURL.String(), Format: "plain", Source: text, Gemtext: gemtext}, err
	}
	if mediaType != "" && mediaType != "text/html" && mediaType != "application/xhtml+xml" {
		return result, fmt.Errorf("unsupported content type %s", mediaType)
	}

	article, articleErr := readability.FromReader(bytes.NewReader(body), finalURL)
	if articleErr == nil && article.Node != nil {
		var cleanHTML, cleanText bytes.Buffer
		if err := article.RenderHTML(&cleanHTML); err != nil {
			return result, err
		}
		if err := article.RenderText(&cleanText); err != nil {
			return result, err
		}
		gemtext, err := htmlToGemtext(cleanHTML.String(), finalURL)
		if err != nil {
			return result, err
		}
		title := cleanInline(article.Title())
		return importedPage{
			Title: title, URL: finalURL.String(), Format: "html", Source: strings.TrimSpace(cleanText.String()),
			Gemtext: addTitle(gemtext, title),
		}, nil
	}

	gemtext, err := htmlToGemtext(string(body), finalURL)
	if err != nil {
		return result, err
	}
	title := findHTMLTitle(body)
	return importedPage{
		Title: title, URL: finalURL.String(), Format: "html", Source: htmlPlainText(body),
		Gemtext: addTitle(gemtext, title),
	}, nil
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("page is larger than %d MB", limit>>20)
	}
	return data, nil
}

func addTitle(gemtext, title string) string {
	title = cleanInline(title)
	if title == "" {
		return gemtext
	}
	heading := "# " + title
	if strings.HasPrefix(gemtext, heading+"\n") {
		return gemtext
	}
	if strings.TrimSpace(gemtext) == "" {
		return heading + "\n"
	}
	return heading + "\n\n" + gemtext
}

func findHTMLTitle(body []byte) string {
	doc, err := xhtml.Parse(bytes.NewReader(body))
	if err != nil {
		return "Untitled"
	}
	var find func(*xhtml.Node) string
	find = func(node *xhtml.Node) string {
		if node.Type == xhtml.ElementNode && strings.EqualFold(node.Data, "title") {
			return cleanInline(textContent(node))
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if title := find(child); title != "" {
				return title
			}
		}
		return ""
	}
	if title := find(doc); title != "" {
		return title
	}
	return "Untitled"
}

func htmlPlainText(body []byte) string {
	doc, err := xhtml.Parse(bytes.NewReader(body))
	if err != nil {
		return ""
	}
	return cleanInline(textContent(doc))
}

func titleFromURL(value *url.URL) string {
	name := strings.Trim(strings.TrimSuffix(filepath.Base(value.Path), filepath.Ext(value.Path)), "-_")
	if name == "" || name == "." {
		name = value.Hostname()
	}
	name = strings.ReplaceAll(name, "-", " ")
	name = strings.ReplaceAll(name, "_", " ")
	if name == "" {
		return "Untitled"
	}
	return name
}

func parseForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		return errors.New("form is too large or invalid")
	}
	return nil
}

func normalizeNewlines(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(value, "\r", "\n")
}

func (a *app) ownerPath() string {
	return filepath.Join(a.dataDir, "owner.json")
}

func (a *app) ownerExists() bool {
	_, err := os.Stat(a.ownerPath())
	return err == nil
}

func (a *app) readOwner() (ownerConfig, error) {
	var config ownerConfig
	data, err := os.ReadFile(a.ownerPath())
	if err != nil {
		return config, err
	}
	err = json.Unmarshal(data, &config)
	return config, err
}

func (a *app) startSession(w http.ResponseWriter, r *http.Request) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		panic(err)
	}
	token := hex.EncodeToString(value)
	expires := time.Now().Add(7 * 24 * time.Hour)
	a.sessionsMu.Lock()
	a.sessions[token] = expires
	a.sessionsMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires,
		HttpOnly: true, Secure: requestIsSecure(r), SameSite: http.SameSiteLaxMode,
	})
}

func (a *app) hasSession(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	a.sessionsMu.Lock()
	defer a.sessionsMu.Unlock()
	expires, ok := a.sessions[cookie.Value]
	if !ok || time.Now().After(expires) {
		delete(a.sessions, cookie.Value)
		return false
	}
	return true
}

func requestIsSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (a *app) render(w http.ResponseWriter, status int, name string, data pageData) {
	var output bytes.Buffer
	if err := a.tmpl.ExecuteTemplate(&output, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := output.WriteTo(w); err != nil {
		log.Printf("write response: %v", err)
	}
}

func (a *app) renderError(w http.ResponseWriter, status int, message string) {
	a.render(w, status, "error", pageData{PageTitle: "Error", Error: message})
}
