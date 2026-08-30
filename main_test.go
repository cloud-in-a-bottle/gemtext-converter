package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestStandaloneOwnerAndDocumentFlow(t *testing.T) {
	a := newTestApp(t, false)
	handler := a.routes()

	response := request(t, handler, http.MethodGet, "/", nil, nil, false)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/setup" {
		t.Fatalf("initial request = %d %q, want setup redirect", response.Code, response.Header().Get("Location"))
	}

	response = request(t, handler, http.MethodPost, "/setup", url.Values{
		"password": {"simple-password"},
		"confirm":  {"simple-password"},
	}, nil, false)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("setup = %d %q", response.Code, response.Header().Get("Location"))
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie {
		t.Fatalf("setup cookies = %#v", cookies)
	}
	ownerCookie := cookies[0]

	response = request(t, handler, http.MethodPost, "/convert", url.Values{
		"mode":       {"text"},
		"title":      {"A note"},
		"format":     {"markdown"},
		"source_url": {"https://example.com/note"},
		"source":     {"# Hello\n\nRead [this](https://example.com/read)."},
	}, ownerCookie, false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "=&gt; https://example.com/read this") {
		t.Fatalf("conversion failed: %d %s", response.Code, response.Body.String())
	}

	response = request(t, handler, http.MethodPost, "/save", url.Values{
		"title":         {"A note"},
		"source_format": {"markdown"},
		"source_url":    {"https://example.com/note"},
		"source":        {"# Hello\r\n\r\nSource text."},
		"gemtext":       {"# Edited\r\n\r\nThe saved text.\r\n"},
		"public":        {"on"},
	}, ownerCookie, false)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", response.Code, response.Body.String())
	}
	location := response.Header().Get("Location")
	id := strings.TrimPrefix(location, "/documents/")
	if !validID(id) {
		t.Fatalf("save location = %q", location)
	}
	saved, err := a.loadDocument(id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(saved.Source, "\r") || strings.Contains(saved.Gemtext, "\r") {
		t.Fatalf("saved document retained CR characters: %#v", saved)
	}

	response = request(t, handler, http.MethodGet, "/p/"+id, nil, nil, false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "# Edited") {
		t.Fatalf("public Gemtext page = %d: %s", response.Code, response.Body.String())
	}
	response = request(t, handler, http.MethodGet, "/p/"+id+"?view=html", nil, nil, false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "<h1>Edited</h1>") {
		t.Fatalf("rendered public page = %d: %s", response.Code, response.Body.String())
	}
	response = request(t, handler, http.MethodGet, "/p/"+id+".gmi", nil, nil, false)
	if response.Code != http.StatusOK || response.Body.String() != "# Edited\n\nThe saved text.\n" {
		t.Fatalf("raw Gemtext = %d %q", response.Code, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "text/gemini; charset=utf-8" {
		t.Fatalf("raw content type = %q", contentType)
	}

	response = request(t, handler, http.MethodPost, "/save", url.Values{
		"id":            {id},
		"title":         {"A note"},
		"source_format": {"markdown"},
		"source":        {"# Hello"},
		"gemtext":       {"# Private now\n"},
	}, ownerCookie, false)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("private update = %d", response.Code)
	}
	response = request(t, handler, http.MethodGet, "/p/"+id, nil, nil, false)
	if response.Code != http.StatusNotFound {
		t.Fatalf("private public route = %d, want 404", response.Code)
	}
}

func TestOpenHostOwnerHeader(t *testing.T) {
	a := newTestApp(t, true)
	handler := a.routes()

	response := request(t, handler, http.MethodGet, "/", nil, nil, false)
	if response.Code != http.StatusForbidden {
		t.Fatalf("anonymous home = %d, want 403", response.Code)
	}
	response = request(t, handler, http.MethodGet, "/", nil, nil, true)
	if response.Code != http.StatusOK {
		t.Fatalf("owner home = %d: %s", response.Code, response.Body.String())
	}
}

func TestFetchPageExtractsArticle(t *testing.T) {
	noise := "This navigation text should not be kept"
	articleText := strings.Repeat("This is the useful article body with enough words to be readable. ", 20)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<!doctype html><html><head><title>Useful article</title></head><body><nav>"+noise+"</nav><article><h1>Useful article</h1><p>"+articleText+"</p><p><a href=\"/more\">More reading</a></p></article></body></html>")
	}))
	defer page.Close()

	a := newTestApp(t, false)
	result, err := a.fetchPage(t.Context(), page.URL)
	if err != nil {
		t.Fatal(err)
	}
	if result.Title != "Useful article" {
		t.Fatalf("title = %q", result.Title)
	}
	if strings.Contains(result.Source, noise) {
		t.Fatalf("source kept navigation: %q", result.Source)
	}
	if !strings.Contains(result.Source, "useful article body") {
		t.Fatalf("source omitted article: %q", result.Source)
	}
	if !strings.Contains(result.Gemtext, "=> "+page.URL+"/more More reading") {
		t.Fatalf("Gemtext did not resolve article link: %q", result.Gemtext)
	}
}

func TestFetchPageRejectsLargeResponse(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Date", time.Now().Format(http.TimeFormat))
		io.WriteString(w, strings.Repeat("x", maxPageBytes+1))
	}))
	defer page.Close()

	a := newTestApp(t, false)
	_, err := a.fetchPage(t.Context(), page.URL)
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("large response error = %v", err)
	}
}

func newTestApp(t *testing.T, openhost bool) *app {
	t.Helper()
	dataDir := t.TempDir()
	if openhost {
		t.Setenv("OPENHOST_APP_DATA_DIR", dataDir)
		t.Setenv("DATA_DIR", "")
	} else {
		t.Setenv("OPENHOST_APP_DATA_DIR", "")
		t.Setenv("DATA_DIR", dataDir)
	}
	a, err := newApp()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func request(t *testing.T, handler http.Handler, method, target string, form url.Values, cookie *http.Cookie, owner bool) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if owner {
		req.Header.Set(ownerHeader, "true")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}
