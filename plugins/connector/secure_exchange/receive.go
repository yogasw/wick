package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type receivedFile struct {
	Path string `json:"path"`
	Name string `json:"filename"`
	Size int    `json:"bytes"`
}

// waitReady checks only receipt metadata. It uses the same owner check even
// before the file is ready, so no other account can observe its state.
func (s *Service) waitReady(ctx context.Context, owner, id string, wait time.Duration) (bool, error) {
	if owner == "" || len(id) != 64 {
		return false, errors.New("incoming transfer unavailable")
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for {
		var row Exchange
		err := s.db.WithContext(ctx).Select("ready").
			Where("id = ? AND owner = ? AND direction = ? AND expires > ?", id, owner, "to_shell", time.Now().UTC()).Take(&row).Error
		if err != nil {
			return false, errors.New("incoming transfer unavailable")
		}
		if row.Ready || wait <= 0 {
			return row.Ready, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, nil
		case <-poll.C:
		}
	}
}

func (s *Service) receiveFile(ctx context.Context, owner, id, dir string) (receivedFile, error) {
	p, k, ok := s.find(ctx, id, owner, "")
	if !ok || !p.Ready || p.Direction != "to_shell" {
		return receivedFile{}, errors.New("incoming transfer unavailable")
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return receivedFile{}, errors.New("too many active transfers")
	}

	db := s.db.WithContext(ctx)
	var row Exchange
	query := "id = ? AND owner = ? AND expires > ?"
	if db.Select("payload").Where(query, p.ID, owner, time.Now().UTC()).Take(&row).Error != nil {
		return receivedFile{}, errors.New("incoming transfer unavailable")
	}
	a, err := k.cipher()
	if err != nil {
		return receivedFile{}, errors.New("cannot decrypt transfer")
	}
	data, err := a.Open(nil, nil, row.Payload, []byte(p.ID))
	if err != nil {
		return receivedFile{}, errors.New("cannot decrypt transfer")
	}
	defer clear(data)

	// Allocate a new private directory. No caller-controlled path or
	// existing file can be overwritten.
	folder, err := os.MkdirTemp(dir, "received-")
	if err != nil {
		return receivedFile{}, errors.New("cannot create private output directory")
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(folder)
		}
	}()
	name := filename(url.PathEscape(k.Name))
	if filepath.VolumeName(name) != "" || !filepath.IsLocal(name) {
		name = "transfer.bin"
	}
	path := filepath.Join(folder, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return receivedFile{}, errors.New("cannot create private output file")
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return receivedFile{}, errors.New("cannot save transfer")
	}
	if err := ctx.Err(); err != nil {
		return receivedFile{}, err
	}
	// Publish the path only after the atomic redeem. A losing concurrent
	// receiver discards its private copy. Failed local writes do not burn it.
	if p.Once {
		deleted := db.Delete(&Exchange{}, query, p.ID, owner, time.Now().UTC())
		if deleted.Error != nil || deleted.RowsAffected != 1 {
			return receivedFile{}, errors.New("transfer already read or expired")
		}
	}
	keep = true
	return receivedFile{Path: path, Name: name, Size: len(data)}, nil
}
