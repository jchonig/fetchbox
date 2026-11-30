package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDriveRESTListPaginates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files" {
			http.NotFound(w, r)
			return
		}
		if q := r.URL.Query().Get("q"); q != "'abc' in parents and trashed=false" {
			t.Errorf("q = %q", q)
		}
		if r.URL.Query().Get("pageToken") == "" {
			fmt.Fprint(w, `{"nextPageToken":"p2","files":[{"id":"1","name":"a.pdf","mimeType":"application/pdf","size":"12","md5Checksum":"x","capabilities":{"canTrash":true}}]}`)
			return
		}
		fmt.Fprint(w, `{"files":[{"id":"2","name":"Sub","mimeType":"application/vnd.google-apps.folder"}]}`)
	}))
	defer srv.Close()

	c := &driveREST{http: srv.Client(), base: srv.URL}
	files, err := c.ListChildren("abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("got %d files, want 2", len(files))
	}
	if files[0].Size != 12 || !files[0].Capabilities.CanTrash || files[0].MD5 != "x" {
		t.Errorf("file 0 = %+v", files[0])
	}
	if files[1].MimeType != driveFolderMime {
		t.Errorf("file 1 = %+v", files[1])
	}
}

func TestDriveRESTDownloadAndTrash(t *testing.T) {
	var trashBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files/id1" && r.URL.Query().Get("alt") == "media":
			fmt.Fprint(w, "content")
		case r.Method == http.MethodPatch && r.URL.Path == "/files/id1":
			b, _ := io.ReadAll(r.Body)
			trashBody = string(b)
			fmt.Fprint(w, `{"id":"id1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"message":"File not found"}}`)
		}
	}))
	defer srv.Close()

	c := &driveREST{http: srv.Client(), base: srv.URL}
	var buf bytes.Buffer
	if err := c.Download("id1", &buf); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "content" {
		t.Errorf("download = %q", buf.String())
	}
	if err := c.Trash("id1"); err != nil {
		t.Fatal(err)
	}
	if trashBody != `{"trashed":true}` {
		t.Errorf("trash body = %q", trashBody)
	}
	err := c.Download("missing", &buf)
	if err == nil || !strings.Contains(err.Error(), "File not found") {
		t.Errorf("want API message in error, got %v", err)
	}
}
