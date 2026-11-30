package main

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

// fakeDrive is a test double for DriveClient.
type fakeDrive struct {
	children map[string][]DriveFile
	content  map[string][]byte
	listErr  map[string]error
	trashErr error
	trashed  []string
}

func newFakeDrive() *fakeDrive {
	return &fakeDrive{
		children: map[string][]DriveFile{},
		content:  map[string][]byte{},
		listErr:  map[string]error{},
	}
}

// addFile adds a trashable binary file with content under parent.
func (d *fakeDrive) addFile(parent, id, name string, data []byte) {
	f := DriveFile{ID: id, Name: name, MimeType: "application/pdf",
		Size: int64(len(data)), MD5: md5hex(data)}
	f.Capabilities.CanTrash = true
	d.children[parent] = append(d.children[parent], f)
	d.content[id] = data
}

func (d *fakeDrive) ListChildren(id string) ([]DriveFile, error) {
	if err := d.listErr[id]; err != nil {
		return nil, err
	}
	return d.children[id], nil
}

func (d *fakeDrive) Download(id string, w io.Writer) error {
	_, err := w.Write(d.content[id])
	return err
}

func (d *fakeDrive) Trash(id string) error {
	if d.trashErr != nil {
		return d.trashErr
	}
	d.trashed = append(d.trashed, id)
	return nil
}

// fakeStore is a test double for FileStore.
type fakeStore struct {
	files     map[string][]byte
	putErr    error
	statDelta int64 // added to reported sizes after Put, to simulate a bad upload
	puts      []string
}

func newFakeStore() *fakeStore { return &fakeStore{files: map[string][]byte{}} }

func (s *fakeStore) Stat(name string) (int64, bool, error) {
	data, ok := s.files[name]
	if !ok {
		return 0, false, nil
	}
	return int64(len(data)) + s.statDelta, true, nil
}

func (s *fakeStore) Get(name string, w io.Writer) error {
	_, err := w.Write(s.files[name])
	return err
}

func (s *fakeStore) Put(name string, r io.Reader, size int64) error {
	if s.putErr != nil {
		return s.putErr
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return errors.New("size mismatch")
	}
	s.files[name] = data
	s.puts = append(s.puts, name)
	return nil
}

func md5hex(b []byte) string {
	h := md5.Sum(b)
	return hex.EncodeToString(h[:])
}

func TestDriveSyncRecursesAndFlattens(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "a.pdf", []byte("aaa"))
	d.children["root"] = append(d.children["root"], DriveFile{ID: "sub", Name: "Sub", MimeType: driveFolderMime})
	d.addFile("sub", "f2", "b.pdf", []byte("bbbb"))
	s := newFakeStore()

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if string(s.files["a.pdf"]) != "aaa" || string(s.files["b.pdf"]) != "bbbb" {
		t.Errorf("stored files: %v", s.files)
	}
	if len(d.trashed) != 2 {
		t.Errorf("trashed %v, want f1 and f2", d.trashed)
	}
}

func TestDriveSyncSkipsNativeAndUntrashable(t *testing.T) {
	d := newFakeDrive()
	doc := DriveFile{ID: "doc", Name: "Notes", MimeType: "application/vnd.google-apps.document"}
	doc.Capabilities.CanTrash = true
	shared := DriveFile{ID: "sh", Name: "shared.pdf", MimeType: "application/pdf", Size: 1}
	d.children["root"] = []DriveFile{doc, shared}
	d.content["sh"] = []byte("x")
	s := newFakeStore()

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if len(s.puts) != 0 || len(d.trashed) != 0 {
		t.Errorf("puts %v trashed %v, want none", s.puts, d.trashed)
	}
}

func TestDriveSyncSuffixOnClash(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "scan.pdf", []byte("new"))
	s := newFakeStore()
	s.files["scan.pdf"] = []byte("old content")
	s.files["scan (1).pdf"] = []byte("xyz") // same size, different content

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if string(s.files["scan (2).pdf"]) != "new" {
		t.Errorf("files: %v, want new content at scan (2).pdf", s.files)
	}
	if string(s.files["scan.pdf"]) != "old content" {
		t.Error("existing file was overwritten")
	}
	if len(d.trashed) != 1 {
		t.Errorf("trashed %v", d.trashed)
	}
}

func TestDriveSyncAlreadyStored(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "scan.pdf", []byte("same"))
	s := newFakeStore()
	s.files["scan.pdf"] = []byte("same")

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if len(s.puts) != 0 {
		t.Errorf("unexpected upload %v", s.puts)
	}
	if len(d.trashed) != 1 {
		t.Errorf("trashed %v, want f1", d.trashed)
	}
}

func TestDriveSyncVerifyFailNoTrash(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "a.pdf", []byte("aaa"))
	s := newFakeStore()
	s.statDelta = -1

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if len(d.trashed) != 0 {
		t.Errorf("trashed %v after failed verify", d.trashed)
	}
}

func TestDriveSyncUploadErrorNoTrash(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "a.pdf", []byte("aaa"))
	s := newFakeStore()
	s.putErr = errors.New("boom")

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if len(d.trashed) != 0 {
		t.Errorf("trashed %v after failed upload", d.trashed)
	}
}

func TestDriveSyncChecksumMismatch(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "a.pdf", []byte("aaa"))
	d.content["f1"] = []byte("corrupted")
	s := newFakeStore()

	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatal(err)
	}
	if len(s.puts) != 0 || len(d.trashed) != 0 {
		t.Errorf("puts %v trashed %v, want none", s.puts, d.trashed)
	}
}

func TestDriveSyncNoop(t *testing.T) {
	d := newFakeDrive()
	d.addFile("root", "f1", "a.pdf", []byte("aaa"))
	s := newFakeStore()

	if err := processDriveFolder(d, s, "root", "t", true, noopLogger); err != nil {
		t.Fatal(err)
	}
	if len(s.puts) != 0 || len(d.trashed) != 0 {
		t.Errorf("noop changed state: puts %v trashed %v", s.puts, d.trashed)
	}
}

func TestDriveSyncListErrors(t *testing.T) {
	d := newFakeDrive()
	d.listErr["root"] = errors.New("forbidden")
	if err := processDriveFolder(d, newFakeStore(), "root", "t", false, noopLogger); err == nil {
		t.Error("expected error when top-level list fails")
	}

	d = newFakeDrive()
	d.children["root"] = []DriveFile{{ID: "sub", MimeType: driveFolderMime}}
	d.addFile("root", "f1", "a.pdf", []byte("aaa"))
	d.listErr["sub"] = errors.New("forbidden")
	s := newFakeStore()
	if err := processDriveFolder(d, s, "root", "t", false, noopLogger); err != nil {
		t.Fatalf("subfolder error should not fail the pass: %v", err)
	}
	if !bytes.Equal(s.files["a.pdf"], []byte("aaa")) {
		t.Error("top-level file not processed after subfolder error")
	}
}

func TestSuffixName(t *testing.T) {
	cases := []struct {
		name string
		n    int
		want string
	}{
		{"a.pdf", 0, "a.pdf"},
		{"a.pdf", 1, "a (1).pdf"},
		{"noext", 2, "noext (2)"},
		{".env", 1, ".env (1)"},
	}
	for _, c := range cases {
		if got := suffixName(c.name, c.n); got != c.want {
			t.Errorf("suffixName(%q, %d) = %q, want %q", c.name, c.n, got, c.want)
		}
	}
}

func TestSafeFileName(t *testing.T) {
	if got := safeFileName("a/b.pdf"); got != "a_b.pdf" {
		t.Errorf("got %q", got)
	}
	if got := safeFileName(".."); got != "unnamed" {
		t.Errorf("got %q", got)
	}
}
