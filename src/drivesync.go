package main

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// maxNameSuffix bounds the "name (N).ext" search on name clashes.
const maxNameSuffix = 1000

// processDriveFolder moves every binary file in folderID and its subfolders
// into store (flattened), trashing each Drive file once its upload is
// verified. Google-native files and files the user can't trash are left in
// place. It returns an error only when the top-level folder can't be listed;
// per-file and subfolder failures are logged and retried on the next pass.
func processDriveFolder(client DriveClient, store FileStore, folderID, label string, noop bool, l *logger) error {
	files, err := walkDriveFolder(client, folderID, label)
	if err != nil {
		return err
	}
	l.infof("[%s] found %d file(s)", label, len(files))

	for _, f := range files {
		if err := syncDriveFile(client, store, f, noop, l); err != nil {
			log.Printf("[%s] %q: %v", label, f.Name, err)
		}
	}
	return nil
}

// walkDriveFolder returns the files to move under folderID, recursing into
// subfolders and logging skipped items.
func walkDriveFolder(client DriveClient, folderID, label string) ([]DriveFile, error) {
	var files []DriveFile
	visited := map[string]bool{folderID: true}
	queue := []string{folderID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		items, err := client.ListChildren(id)
		if err != nil {
			if id == folderID {
				return nil, err
			}
			log.Printf("[%s] subfolder %s: %v", label, id, err)
			continue
		}
		for _, it := range items {
			switch {
			case it.MimeType == driveFolderMime:
				if !visited[it.ID] {
					visited[it.ID] = true
					queue = append(queue, it.ID)
				}
			case strings.HasPrefix(it.MimeType, driveNativePrefix):
				log.Printf("[%s] skipping %q: Google-native file (%s)", label, it.Name, it.MimeType)
			case !it.Capabilities.CanTrash:
				log.Printf("[%s] skipping %q: no permission to trash it", label, it.Name)
			default:
				files = append(files, it)
			}
		}
	}
	return files, nil
}

// syncDriveFile downloads f, uploads it under a free name (or recognises an
// identical copy already in store), verifies the stored size, and trashes f.
func syncDriveFile(client DriveClient, store FileStore, f DriveFile, noop bool, l *logger) error {
	name := safeFileName(f.Name)
	if noop {
		log.Printf("  would move %q (%d bytes) to %q and trash it", f.Name, f.Size, name)
		return nil
	}

	tmp, err := os.CreateTemp("", "fetchbox-drive-*")
	if err != nil {
		return fmt.Errorf("temp file: %w", err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	h := md5.New()
	if err := client.Download(f.ID, io.MultiWriter(tmp, h)); err != nil {
		return err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if f.MD5 != "" && sum != f.MD5 {
		return fmt.Errorf("download checksum %s != Drive's %s", sum, f.MD5)
	}
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return fmt.Errorf("temp file: %w", err)
	}

	target, dup, err := pickTargetName(store, name, size, sum)
	if err != nil {
		return err
	}
	if dup {
		log.Printf("  %q already stored as %q", f.Name, target)
	} else {
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("temp file: %w", err)
		}
		if err := store.Put(target, tmp, size); err != nil {
			return err
		}
		got, exists, err := store.Stat(target)
		if err != nil {
			return fmt.Errorf("verify %q: %w", target, err)
		}
		if !exists || got != size {
			return fmt.Errorf("verify %q: stored size %d (exists=%v), want %d; not trashing",
				target, got, exists, size)
		}
		log.Printf("  uploaded %q as %q (%d bytes)", f.Name, target, size)
	}

	if err := client.Trash(f.ID); err != nil {
		return err
	}
	l.infof("  trashed %q in Drive", f.Name)
	return nil
}

// pickTargetName returns the first of name, "name (1).ext", ... that is free
// in store. If a candidate already holds identical content (same size and
// MD5), it returns that name with dup=true so the upload can be skipped.
func pickTargetName(store FileStore, name string, size int64, sum string) (string, bool, error) {
	for i := 0; i < maxNameSuffix; i++ {
		cand := suffixName(name, i)
		got, exists, err := store.Stat(cand)
		if err != nil {
			return "", false, fmt.Errorf("check %q: %w", cand, err)
		}
		if !exists {
			return cand, false, nil
		}
		if got == size {
			h := md5.New()
			if err := store.Get(cand, h); err != nil {
				return "", false, fmt.Errorf("compare %q: %w", cand, err)
			}
			if hex.EncodeToString(h.Sum(nil)) == sum {
				return cand, true, nil
			}
		}
	}
	return "", false, fmt.Errorf("no free name for %q after %d tries", name, maxNameSuffix)
}

// suffixName returns name for n == 0, else "base (n).ext".
func suffixName(name string, n int) string {
	if n == 0 {
		return name
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" { // dotfile such as ".env"
		return fmt.Sprintf("%s (%d)", name, n)
	}
	return fmt.Sprintf("%s (%d)%s", base, n, ext)
}

// safeFileName makes a Drive name usable as a single WebDAV path segment.
func safeFileName(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	if name == "" || name == "." || name == ".." {
		return "unnamed"
	}
	return name
}
