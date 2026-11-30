package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebDAVUpload(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotBody   []byte
		gotAuth   string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	t.Setenv("TEST_WEBDAV_PASS", "testpass")

	// Build a webdav:// URL pointing at the test server (http underneath).
	// httptest.Server uses http, so we use webdav:// → http.
	stor := &Storage{
		Type:        "webdav",
		URL:         "webdav://user@" + srv.Listener.Addr().String() + "/",
		PasswordEnv: "TEST_WEBDAV_PASS",
	}

	u, err := newWebDAVUploader(stor, "/files/")
	if err != nil {
		t.Fatalf("newWebDAVUploader: %v", err)
	}

	payload := []byte("hello webdav")
	if err := u.Upload("doc.txt", payload); err != nil {
		t.Fatalf("Upload: %v", err)
	}

	if gotMethod != http.MethodPut {
		t.Errorf("method: got %q, want PUT", gotMethod)
	}
	if gotPath != "/files/doc.txt" {
		t.Errorf("path: got %q, want /files/doc.txt", gotPath)
	}
	if string(gotBody) != string(payload) {
		t.Errorf("body: got %q, want %q", gotBody, payload)
	}
	if gotAuth == "" {
		t.Error("expected Authorization header")
	}
}

func TestWebDAVUploadError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	t.Setenv("TEST_WEBDAV_PASS", "testpass")

	stor := &Storage{
		Type:        "webdav",
		URL:         "webdav://" + srv.Listener.Addr().String() + "/",
		PasswordEnv: "TEST_WEBDAV_PASS",
	}
	u, err := newWebDAVUploader(stor, "/")
	if err != nil {
		t.Fatalf("newWebDAVUploader: %v", err)
	}

	err = u.Upload("file.txt", []byte("data"))
	if err == nil {
		t.Fatal("expected error for HTTP 403, got nil")
	}
}

func TestWebDAVUnsupportedType(t *testing.T) {
	stor := &Storage{Type: "s3", URL: "s3://bucket/"}
	_, err := newWebDAVUploader(stor, "/")
	if err == nil {
		t.Fatal("expected error for unsupported type, got nil")
	}
}

func TestWebDAVBadScheme(t *testing.T) {
	stor := &Storage{Type: "webdav", URL: "https://host/path"}
	_, err := newWebDAVUploader(stor, "/")
	if err == nil {
		t.Fatal("expected error for non-webdav scheme, got nil")
	}
}

func newTestStore(t *testing.T, h http.HandlerFunc) FileStore {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv("TEST_WEBDAV_PASS", "testpass")
	s, err := newWebDAVStore(&Storage{
		Type:        "webdav",
		URL:         "webdav://user@" + srv.Listener.Addr().String() + "/",
		PasswordEnv: "TEST_WEBDAV_PASS",
	}, "/files/")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWebDAVStat(t *testing.T) {
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.Header.Get("Depth") != "0" {
			t.Errorf("method %s depth %q", r.Method, r.Header.Get("Depth"))
		}
		if r.URL.Path != "/files/a b.pdf" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<?xml version="1.0"?>
<d:multistatus xmlns:d="DAV:"><d:response><d:href>/files/a%20b.pdf</d:href>
<d:propstat><d:prop><d:getcontentlength>42</d:getcontentlength></d:prop>
<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
	})

	size, exists, err := s.Stat("a b.pdf")
	if err != nil || !exists || size != 42 {
		t.Errorf("Stat = %d, %v, %v; want 42, true, nil", size, exists, err)
	}
	_, exists, err = s.Stat("missing.pdf")
	if err != nil || exists {
		t.Errorf("Stat missing = %v, %v; want false, nil", exists, err)
	}
}

func TestWebDAVPutGetEscapesName(t *testing.T) {
	var gotURI string
	stored := map[string]string{}
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.RequestURI
		switch r.Method {
		case http.MethodPut:
			if r.ContentLength != 5 {
				t.Errorf("content length %d", r.ContentLength)
			}
			b, _ := io.ReadAll(r.Body)
			stored[r.URL.Path] = string(b)
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			io.WriteString(w, stored[r.URL.Path])
		}
	})

	if err := s.Put("x #1?.pdf", strings.NewReader("hello"), 5); err != nil {
		t.Fatal(err)
	}
	if gotURI != "/files/x%20%231%3F.pdf" {
		t.Errorf("request URI = %q", gotURI)
	}
	var buf strings.Builder
	if err := s.Get("x #1?.pdf", &buf); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "hello" {
		t.Errorf("Get = %q", buf.String())
	}
}
