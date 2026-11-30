package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// FileStore is the storage interface used by the Drive sweep: it needs to
// check what is already there and verify uploads, not just PUT.
type FileStore interface {
	// Stat reports the size of name, or exists=false if it is absent.
	Stat(name string) (size int64, exists bool, err error)
	// Get writes the content of name to w.
	Get(name string, w io.Writer) error
	// Put uploads size bytes from r as name, replacing any existing file.
	Put(name string, r io.Reader, size int64) error
}

type webDAVUploader struct {
	baseURL  string
	username string
	password string
}

// newWebDAVUploader constructs an uploader from a Storage definition and a per-folder path.
// s.URL must use the webdavs:// or webdav:// scheme with an optional embedded username,
// e.g. webdavs://user@host/remote.php/webdav/base/
func newWebDAVUploader(s *Storage, path string) (FileUploader, error) {
	return newWebDAVClient(s, path)
}

// newWebDAVStore is newWebDAVUploader for the FileStore interface.
func newWebDAVStore(s *Storage, path string) (FileStore, error) {
	return newWebDAVClient(s, path)
}

func newWebDAVClient(s *Storage, path string) (*webDAVUploader, error) {
	if s.Type != "webdav" {
		return nil, fmt.Errorf("unsupported storage type %q", s.Type)
	}

	parsed, err := url.Parse(s.URL)
	if err != nil {
		return nil, fmt.Errorf("parse storage url: %w", err)
	}

	var scheme string
	switch parsed.Scheme {
	case "webdavs":
		scheme = "https"
	case "webdav":
		scheme = "http"
	default:
		return nil, fmt.Errorf("storage url must use webdav:// or webdavs:// scheme, got %q", parsed.Scheme)
	}

	username := ""
	if parsed.User != nil {
		username = parsed.User.Username()
	}

	password, err := getSecret(s.PasswordEnv, "fetchbox:webdav", username+"@"+parsed.Host)
	if err != nil {
		return nil, fmt.Errorf("get webdav password: %w", err)
	}

	basePath := strings.TrimRight(parsed.Path, "/") + "/" + strings.TrimLeft(path, "/")
	httpURL := &url.URL{Scheme: scheme, Host: parsed.Host, Path: basePath}

	return &webDAVUploader{
		baseURL:  strings.TrimRight(httpURL.String(), "/"),
		username: username,
		password: password,
	}, nil
}

// fileURL returns the URL of name under the base path, escaping it so that
// names containing spaces, '#' or '?' address the right file.
func (w *webDAVUploader) fileURL(name string) string {
	return w.baseURL + "/" + url.PathEscape(name)
}

func (w *webDAVUploader) do(method, name string, body io.Reader, size int64, hdr map[string]string) (*http.Response, error) {
	u := w.fileURL(name)
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if w.username != "" {
		req.SetBasicAuth(w.username, w.password)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", strings.ToLower(method), u, err)
	}
	return resp, nil
}

func (w *webDAVUploader) Upload(filename string, data []byte) error {
	return w.Put(filename, bytes.NewReader(data), int64(len(data)))
}

func (w *webDAVUploader) Put(name string, r io.Reader, size int64) error {
	resp, err := w.do(http.MethodPut, name, r, size,
		map[string]string{"Content-Type": "application/octet-stream"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("put %s: HTTP %d", w.fileURL(name), resp.StatusCode)
	}
	return nil
}

func (w *webDAVUploader) Get(name string, out io.Writer) error {
	resp, err := w.do(http.MethodGet, name, nil, -1, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("get %s: HTTP %d", w.fileURL(name), resp.StatusCode)
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return fmt.Errorf("get %s: %w", w.fileURL(name), err)
	}
	return nil
}

const propfindLength = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:"><d:prop><d:getcontentlength/></d:prop></d:propfind>`

// davMultistatus matches a PROPFIND reply; element names match in any
// namespace.
type davMultistatus struct {
	Responses []struct {
		Propstats []struct {
			Prop struct {
				ContentLength string `xml:"getcontentlength"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

func (w *webDAVUploader) Stat(name string) (int64, bool, error) {
	body := strings.NewReader(propfindLength)
	resp, err := w.do("PROPFIND", name, body, int64(body.Len()),
		map[string]string{"Depth": "0", "Content-Type": "application/xml; charset=utf-8"})
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return 0, false, nil
	case http.StatusMultiStatus:
	default:
		return 0, false, fmt.Errorf("propfind %s: HTTP %d", w.fileURL(name), resp.StatusCode)
	}

	var ms davMultistatus
	if err := xml.NewDecoder(resp.Body).Decode(&ms); err != nil {
		return 0, false, fmt.Errorf("propfind %s: %w", w.fileURL(name), err)
	}
	for _, r := range ms.Responses {
		for _, ps := range r.Propstats {
			if ps.Prop.ContentLength != "" {
				n, err := strconv.ParseInt(ps.Prop.ContentLength, 10, 64)
				if err != nil {
					return 0, false, fmt.Errorf("propfind %s: bad length %q", w.fileURL(name), ps.Prop.ContentLength)
				}
				return n, true, nil
			}
		}
	}
	return 0, false, fmt.Errorf("propfind %s: no getcontentlength (is it a collection?)", w.fileURL(name))
}
