package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"
)

const (
	driveAPIBase    = "https://www.googleapis.com/drive/v3"
	driveFolderMime = "application/vnd.google-apps.folder"
	// Google-native types (Docs, Sheets, shortcuts, ...) have no binary
	// content to download.
	driveNativePrefix = "application/vnd.google-apps."
)

// DriveFile is the subset of Drive file metadata fetchbox uses.
type DriveFile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MimeType     string `json:"mimeType"`
	Size         int64  `json:"size,string"`
	MD5          string `json:"md5Checksum"`
	Capabilities struct {
		CanTrash bool `json:"canTrash"`
	} `json:"capabilities"`
}

// DriveClient abstracts the Drive API for testability.
type DriveClient interface {
	// ListChildren returns the non-trashed items directly in folderID.
	ListChildren(folderID string) ([]DriveFile, error)
	// Download writes the file's content to w.
	Download(fileID string, w io.Writer) error
	// Trash moves the file to the Drive trash.
	Trash(fileID string) error
}

type driveREST struct {
	http *http.Client
	base string
}

// newDriveClient returns a Drive client authenticated as d.Username.
func newDriveClient(d Drive) (DriveClient, error) {
	ts, err := googleTokenSource(d.OAuth2, d.Username)
	if err != nil {
		return nil, fmt.Errorf("oauth2: %w", err)
	}
	return &driveREST{
		http: oauth2.NewClient(context.Background(), ts),
		base: driveAPIBase,
	}, nil
}

func (c *driveREST) ListChildren(folderID string) ([]DriveFile, error) {
	var all []DriveFile
	pageToken := ""
	for {
		q := url.Values{}
		q.Set("q", fmt.Sprintf("'%s' in parents and trashed=false", strings.ReplaceAll(folderID, "'", `\'`)))
		q.Set("fields", "nextPageToken,files(id,name,mimeType,size,md5Checksum,capabilities/canTrash)")
		q.Set("pageSize", "1000")
		q.Set("supportsAllDrives", "true")
		q.Set("includeItemsFromAllDrives", "true")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}

		resp, err := c.http.Get(c.base + "/files?" + q.Encode())
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", folderID, err)
		}
		var page struct {
			NextPageToken string      `json:"nextPageToken"`
			Files         []DriveFile `json:"files"`
		}
		err = decodeDriveResponse(resp, &page)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", folderID, err)
		}
		all = append(all, page.Files...)
		if page.NextPageToken == "" {
			return all, nil
		}
		pageToken = page.NextPageToken
	}
}

func (c *driveREST) Download(fileID string, w io.Writer) error {
	resp, err := c.http.Get(c.base + "/files/" + url.PathEscape(fileID) + "?alt=media&supportsAllDrives=true")
	if err != nil {
		return fmt.Errorf("download %s: %w", fileID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", fileID, driveError(resp))
	}
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("download %s: %w", fileID, err)
	}
	return nil
}

func (c *driveREST) Trash(fileID string) error {
	req, err := http.NewRequest(http.MethodPatch,
		c.base+"/files/"+url.PathEscape(fileID)+"?supportsAllDrives=true",
		strings.NewReader(`{"trashed":true}`))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("trash %s: %w", fileID, err)
	}
	if err := decodeDriveResponse(resp, nil); err != nil {
		return fmt.Errorf("trash %s: %w", fileID, err)
	}
	return nil
}

// decodeDriveResponse checks for a 2xx status, decodes the JSON body into v
// (if non-nil), and closes the body.
func decodeDriveResponse(resp *http.Response, v any) error {
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s", driveError(resp))
	}
	if v == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// driveError formats a non-2xx Drive response, including the API's message.
func driveError(resp *http.Response) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	if body.Error.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", resp.StatusCode, body.Error.Message)
	}
	return fmt.Sprintf("HTTP %d", resp.StatusCode)
}

// listDriveFolders prints the top-level folders of d's My Drive with IDs.
func listDriveFolders(d Drive) error {
	c, err := newDriveClient(d)
	if err != nil {
		return err
	}
	items, err := c.ListChildren("root")
	if err != nil {
		return err
	}
	for _, f := range items {
		if f.MimeType == driveFolderMime {
			fmt.Printf("%s\t%s\n", f.ID, f.Name)
		}
	}
	return nil
}
