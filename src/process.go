package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"sync"
	"time"

	"github.com/emersion/go-message/mail"
)

// MailFetcher abstracts IMAP operations for testability.
type MailFetcher interface {
	Fetch(folder string, unseenOnly bool) ([]RawMessage, error)
	MarkSeen(folder string, uids []uint32) error
	DeleteMessages(folder string, uids []uint32, trashFolder string) error
	// IdleSelected enters IMAP IDLE on the already-selected folder, blocking
	// until a new-mail notification arrives or stop is closed.
	IdleSelected(stop <-chan struct{}) error
	Close() error
}

// FileUploader abstracts file persistence for testability.
type FileUploader interface {
	Upload(filename string, data []byte) error
}

// RawMessage holds a UID and raw RFC 5322 message bytes.
type RawMessage struct {
	UID  uint32
	Data []byte
}

// Attachment is a decoded MIME attachment.
type Attachment struct {
	Filename string
	Data     []byte
}

type processor struct {
	cfg    *Config
	noop   bool
	logger *logger
}

func (p *processor) run() {
	var wg sync.WaitGroup
	for _, mb := range p.cfg.Mailboxes {
		wg.Add(1)
		go func(mb Mailbox) {
			defer wg.Done()
			if err := p.processMailbox(mb); err != nil {
				log.Printf("mailbox %s: %v", mb.Name, err)
			}
		}(mb)
	}
	for _, d := range p.cfg.Drives {
		wg.Add(1)
		go func(d Drive) {
			defer wg.Done()
			if err := p.processDrive(d); err != nil {
				log.Printf("drive %s: %v", d.Name, err)
			}
		}(d)
	}
	wg.Wait()
}

// driveStore returns the FileStore for a Drive folder's destination.
func (p *processor) driveStore(f DriveFolder) (FileStore, error) {
	stor, ok := p.cfg.Storage[f.Storage]
	if !ok {
		return nil, fmt.Errorf("unknown storage %q", f.Storage)
	}
	return newWebDAVStore(stor, f.Path)
}

func (p *processor) processDrive(d Drive) error {
	client, err := newDriveClient(d)
	if err != nil {
		return err
	}
	for _, f := range d.Folders {
		store, err := p.driveStore(f)
		if err != nil {
			log.Printf("[%s/%s] storage error: %v", d.Name, f.label(), err)
			continue
		}
		if err := processDriveFolder(client, store, f.ID, d.Name+"/"+f.label(), p.noop, p.logger); err != nil {
			log.Printf("[%s/%s] %v", d.Name, f.label(), err)
		}
	}
	return nil
}

// watchDriveFolder sweeps a Drive folder every interval until stop is
// closed. Drive has no push equivalent of IMAP IDLE that works without a
// public webhook, so it polls.
func (p *processor) watchDriveFolder(d Drive, f DriveFolder, interval time.Duration, stop <-chan struct{}) {
	label := d.Name + "/" + f.label()
	store, err := p.driveStore(f)
	if err != nil {
		log.Printf("[%s] storage error: %v", label, err)
		return
	}
	client, err := newDriveClient(d)
	if err != nil {
		log.Printf("[%s] %v", label, err)
		return
	}
	log.Printf("[%s] polling every %v", label, interval)

	hadErr := false
	for {
		if err := processDriveFolder(client, store, f.ID, label, p.noop, p.logger); err != nil {
			log.Printf("[%s] process: %v", label, err)
			hadErr = true
		} else if hadErr {
			log.Printf("[%s] process: recovered", label)
			hadErr = false
		}
		select {
		case <-time.After(interval):
		case <-stop:
			return
		}
	}
}

func (p *processor) processMailbox(mb Mailbox) error {
	p.logger.infof("[%s] connecting to %s:%d", mb.Name, mb.Host, mb.Port)
	client, err := newIMAPClient(mb, p.logger, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer client.Close()
	p.logger.infof("[%s] logged in as %s", mb.Name, mb.Username)

	for _, folder := range mb.Folders {
		stor, ok := p.cfg.Storage[folder.Storage]
		if !ok {
			log.Printf("  folder %s: unknown storage %q", folder.Name, folder.Storage)
			continue
		}
		uploader, err := newWebDAVUploader(stor, folder.Path)
		if err != nil {
			log.Printf("  folder %s: storage error: %v", folder.Name, err)
			continue
		}
		if err := processFolder(client, folder.Name, folder.DeleteAfter, mb.TrashFolder, uploader, p.noop, p.logger); err != nil {
			log.Printf("  folder %s: %v", folder.Name, err)
		}
	}
	return nil
}

// watchFolder runs a persistent IDLE loop for a single folder, processing new
// messages as they arrive. It reconnects with exponential backoff on error and
// returns when stop is closed.
func (p *processor) watchFolder(mb Mailbox, folder Folder, stop <-chan struct{}) {
	stor, ok := p.cfg.Storage[folder.Storage]
	if !ok {
		log.Printf("[%s/%s] unknown storage %q", mb.Name, folder.Name, folder.Storage)
		return
	}
	uploader, err := newWebDAVUploader(stor, folder.Path)
	if err != nil {
		log.Printf("[%s/%s] storage error: %v", mb.Name, folder.Name, err)
		return
	}

	backoff := 5 * time.Second
	hadProcErr := false
	for {
		select {
		case <-stop:
			return
		default:
		}

		notify := make(chan struct{}, 1)
		p.logger.infof("[%s/%s] connecting to %s:%d", mb.Name, folder.Name, mb.Host, mb.Port)
		client, err := newIMAPClient(mb, p.logger, notify)
		if err != nil {
			log.Printf("[%s/%s] connect: %v; retry in %v", mb.Name, folder.Name, err, backoff)
			select {
			case <-time.After(backoff):
				backoff = min(backoff*2, 5*time.Minute)
			case <-stop:
				return
			}
			continue
		}
		backoff = 5 * time.Second
		p.logger.infof("[%s/%s] logged in as %s", mb.Name, folder.Name, mb.Username)
		log.Printf("[%s/%s] watching", mb.Name, folder.Name)

		// Initial catch-up: process any messages that arrived while disconnected.
		if err := processFolder(client, folder.Name, folder.DeleteAfter, mb.TrashFolder, uploader, p.noop, p.logger); err != nil {
			log.Printf("[%s/%s] initial process: %v", mb.Name, folder.Name, err)
			hadProcErr = true
			client.Close()
			continue
		}
		if hadProcErr {
			log.Printf("[%s/%s] process: recovered", mb.Name, folder.Name)
			hadProcErr = false
		}

		// IDLE loop: Fetch leaves the folder selected so Idle() follows immediately.
		connOK := true
		for connOK {
			select {
			case <-stop:
				client.Close()
				return
			default:
			}

			if err := client.IdleSelected(stop); err != nil {
				select {
				case <-stop:
					client.Close()
					return
				default:
				}
				log.Printf("[%s/%s] idle: %v", mb.Name, folder.Name, err)
				connOK = false
				break
			}

			// Check for shutdown after waking from IDLE.
			select {
			case <-stop:
				client.Close()
				return
			default:
			}

			// Drain any extra notify to avoid an immediate redundant re-trigger.
			select {
			case <-notify:
			default:
			}

			if err := processFolder(client, folder.Name, folder.DeleteAfter, mb.TrashFolder, uploader, p.noop, p.logger); err != nil {
				log.Printf("[%s/%s] process: %v", mb.Name, folder.Name, err)
				hadProcErr = true
				connOK = false
			}
		}
		client.Close()
	}
}

func processFolder(fetcher MailFetcher, folder string, deleteAfter bool, trashFolder string, uploader FileUploader, noop bool, l *logger) error {
	msgs, err := fetcher.Fetch(folder, !deleteAfter)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}

	if deleteAfter {
		l.infof("[%s] found %d message(s)", folder, len(msgs))
	} else {
		l.infof("[%s] found %d unseen message(s)", folder, len(msgs))
	}

	if len(msgs) == 0 {
		return nil
	}

	var processed []uint32

	for _, msg := range msgs {
		attachments, err := extractAttachments(msg.Data)
		if err != nil {
			log.Printf("  uid %d: parse error: %v", msg.UID, err)
			continue
		}

		saved := true
		for _, att := range attachments {
			l.infof("  uid %d: attachment %q (%d bytes)", msg.UID, att.Filename, len(att.Data))
			if !noop {
				if err := uploader.Upload(att.Filename, att.Data); err != nil {
					log.Printf("  uid %d: upload %q: %v", msg.UID, att.Filename, err)
					saved = false
				} else {
					log.Printf("  uid %d: uploaded %q", msg.UID, att.Filename)
				}
			}
		}

		if saved {
			processed = append(processed, msg.UID)
		}
	}

	if noop || len(processed) == 0 {
		return nil
	}

	if deleteAfter {
		if err := fetcher.DeleteMessages(folder, processed, trashFolder); err != nil {
			return fmt.Errorf("delete messages: %w", err)
		}
	} else {
		if err := fetcher.MarkSeen(folder, processed); err != nil {
			return fmt.Errorf("mark seen: %w", err)
		}
	}

	return nil
}

func extractAttachments(rawMsg []byte) ([]Attachment, error) {
	mr, err := mail.CreateReader(bytes.NewReader(rawMsg))
	if err != nil {
		return nil, fmt.Errorf("parse message: %w", err)
	}

	var attachments []Attachment
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("next part: %w", err)
		}

		ah, ok := p.Header.(*mail.AttachmentHeader)
		if !ok {
			continue
		}

		filename, err := ah.Filename()
		if err != nil || filename == "" {
			continue
		}
		if decoded, err := new(mime.WordDecoder).DecodeHeader(filename); err == nil {
			filename = decoded
		}

		data, err := io.ReadAll(p.Body)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", filename, err)
		}

		attachments = append(attachments, Attachment{Filename: filename, Data: data})
	}

	return attachments, nil
}
