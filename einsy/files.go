package einsy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync/atomic"

	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// localStorage is the one storage this dialect has: the printer's folder on
// the host, which PrusaLink calls "PrusaLink gcodes".
const (
	localStorage = "local"
	copyChunk    = 64 << 10
	folderMode   = 0o750
	fileMode     = 0o640
)

// spool is one printer's folder. Every name resolves inside it through
// os.Root, so no path leaves it.
type spool struct {
	root *os.Root
	busy atomic.Bool
}

var (
	_ connectorapi.Filesystem  = (*Session)(nil)
	_ connectorapi.FileManager = (*Session)(nil)
	_ connectorapi.Transfers   = (*Session)(nil)
)

func openSpool(dir string) (*spool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("einsy: spool %s: %w", dir, err)
	}

	return &spool{root: root}, nil
}

// rel turns a storage-prefixed path into one inside the spool.
func rel(p string) (string, error) {
	if err := connectorapi.RefusePathEscape(p); err != nil {
		return "", err
	}

	p = strings.Trim(p, "/")

	storage, inside, _ := strings.Cut(p, "/")
	if storage != localStorage {
		return "", connectorapi.PathNotAllowed.New("the printer has no such storage").
			With(fault.StringParam("path", p))
	}

	if inside == "" {
		return ".", nil
	}

	return inside, nil
}

func (sp *spool) open(p string) (*os.File, int64, error) {
	name, err := rel(p)
	if err != nil {
		return nil, 0, err
	}

	f, err := sp.root.Open(name)
	if err != nil {
		return nil, 0, fmt.Errorf("einsy: open %s: %w", p, err)
	}

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		_ = f.Close() // read-only

		return nil, 0, connectorapi.ListingRefused.New("the path is not a file").
			With(fault.StringParam("path", p))
	}

	return f, info.Size(), nil
}

// Storages is the one local storage.
func (s *Session) Storages(context.Context) ([]connectorapi.Storage, error) {
	out := []connectorapi.Storage{{Mountpoint: "/" + localStorage, Name: localStorage, Type: "LOCAL"}}

	if s.sdPresent() {
		out = append(
			out,
			connectorapi.Storage{Mountpoint: "/" + sdStorage, Name: sdStorage, Type: "SDCARD", ReadOnly: true},
		)
	}

	return out, nil
}

// List reports one folder of the spool, or the storages at the root.
func (s *Session) List(ctx context.Context, p string) (connectorapi.Listing, error) {
	if strings.Trim(p, "/") == "" {
		storages, _ := s.Storages(ctx) // never fails
		root := connectorapi.Listing{Directory: connectorapi.File{Folder: true}}

		for _, st := range storages {
			root.Entries = append(root.Entries,
				connectorapi.File{Path: st.Name, Name: st.Name, Folder: true, ReadOnly: st.ReadOnly})
		}

		return root, nil
	}

	if storage, _, _ := strings.Cut(strings.Trim(p, "/"), "/"); storage == sdStorage {
		if err := connectorapi.RefusePathEscape(p); err != nil {
			return connectorapi.Listing{}, err
		}

		return s.listSD(p)
	}

	name, err := rel(p)
	if err != nil {
		return connectorapi.Listing{}, err
	}

	info, err := s.files.root.Stat(name)
	if err != nil {
		return connectorapi.Listing{}, listingRefused(p, err)
	}

	clean := path.Join(localStorage, name)
	listing := connectorapi.Listing{Directory: fileOf(clean, info)}

	if !info.IsDir() {
		return listing, nil
	}

	entries, err := fs.ReadDir(s.files.root.FS(), name)
	if err != nil {
		return connectorapi.Listing{}, listingRefused(p, err)
	}

	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue // a transfer in progress
		}

		if ei, infoErr := e.Info(); infoErr == nil {
			listing.Entries = append(listing.Entries, fileOf(path.Join(clean, e.Name()), ei))
		}
	}

	return listing, nil
}

func fileOf(p string, info fs.FileInfo) connectorapi.File {
	f := connectorapi.File{Path: p, Name: path.Base(p), Folder: info.IsDir(), Modified: info.ModTime().Unix()}
	if !info.IsDir() {
		f.Size = info.Size()
	}

	return f
}

var (
	errNoCard     = errors.New("there is no SD card in the printer")
	errNoSuchFile = errors.New("no such file or folder")
)

func listingRefused(p string, err error) error {
	return connectorapi.ListingRefused.New(err.Error()).With(fault.StringParam("path", p))
}

func changeRefused(p string, err error) error {
	return connectorapi.FileChangeRefused.New(err.Error()).With(fault.StringParam("path", p))
}

// CreateFolder makes one folder; one that exists is an error.
func (s *Session) CreateFolder(_ context.Context, p string) error {
	name, err := rel(p)
	if err != nil {
		return err
	}

	if err = s.files.root.Mkdir(name, folderMode); err != nil {
		return changeRefused(p, err)
	}

	return nil
}

// DeleteFile removes one file, never a folder and never the one printing.
func (s *Session) DeleteFile(_ context.Context, p string) error {
	name, err := rel(p)
	if err != nil {
		return err
	}

	if job := s.currentJob(); job != nil && job.path == path.Join(localStorage, name) {
		return changeRefused(p, errors.New("the file is printing"))
	}

	info, err := s.files.root.Stat(name)
	if err != nil {
		return changeRefused(p, err)
	}

	if info.IsDir() {
		return changeRefused(p, errors.New("the path is a folder"))
	}

	if err = s.files.root.Remove(name); err != nil {
		return changeRefused(p, err)
	}

	return nil
}

// DeleteFolder removes an empty folder.
func (s *Session) DeleteFolder(_ context.Context, p string) error {
	name, err := rel(p)
	if err != nil {
		return err
	}

	if name == "." {
		return changeRefused(p, errors.New("the storage itself cannot be removed"))
	}

	if err = s.files.root.Remove(name); err != nil {
		return changeRefused(p, err)
	}

	return nil
}

// Send writes an upload to the spool under a hidden name and renames it into
// place once all of it is there, as PrusaLink does.
func (s *Session) Send(ctx context.Context, up connectorapi.Upload) error {
	name, err := rel(up.Path)
	if err != nil {
		return err
	}

	if !s.files.busy.CompareAndSwap(false, true) {
		return connectorapi.TransferBusy.New("the printer is already taking a file")
	}
	defer s.files.busy.Store(false)

	if job := s.currentJob(); job != nil && job.path == path.Join(localStorage, name) {
		return connectorapi.TransferRefused.New("the file is printing").With(fault.StringParam("path", up.Path))
	}

	part := path.Join(path.Dir(name), "."+path.Base(name)+".part")

	total := up.Content.Size()
	progress := func(sent int64) {
		if up.Progress != nil {
			up.Progress(connectorapi.Progress{Total: total, Sent: sent, Received: sent, Known: true})
		}
	}

	if err = s.copyIn(ctx, part, up.Content, progress); err != nil {
		_ = s.files.root.Remove(part) // a partial file is not kept

		return err
	}

	if err = s.files.root.Rename(part, name); err != nil {
		_ = s.files.root.Remove(part) // a partial file is not kept

		return connectorapi.TransferFailed.New(err.Error())
	}

	info, err := s.files.root.Stat(name)
	if err != nil || info.Size() != total {
		return connectorapi.TransferNotOnStorage.New("the file is not on the storage at its full length")
	}

	return nil
}

func (s *Session) copyIn(ctx context.Context, part string, content connectorapi.Content, progress func(int64)) error {
	src, err := content.Open(ctx, 0)
	if err != nil {
		return connectorapi.TransferFailed.New(err.Error())
	}
	defer func() { _ = src.Close() }() // read-only

	dst, err := s.files.root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return connectorapi.TransferRefused.New(err.Error())
	}

	progress(0)

	var sent int64

	buf := make([]byte, copyChunk)

	for {
		if ctx.Err() != nil {
			_ = dst.Close() // abandoned

			return fmt.Errorf("einsy: transfer: %w", ctx.Err())
		}

		n, readErr := src.Read(buf)
		if n > 0 {
			if _, err = dst.Write(buf[:n]); err != nil {
				_ = dst.Close() // the write error is the one worth reporting

				return connectorapi.TransferFailed.New(err.Error())
			}

			sent += int64(n)
			progress(sent)
		}

		if errors.Is(readErr, io.EOF) {
			break
		}

		if readErr != nil {
			_ = dst.Close() // the read error is the one worth reporting

			return connectorapi.TransferFailed.New(readErr.Error())
		}
	}

	if err = dst.Sync(); err != nil {
		_ = dst.Close() // the sync error is the one worth reporting

		return connectorapi.TransferFailed.New(err.Error())
	}

	if err = dst.Close(); err != nil {
		return connectorapi.TransferFailed.New(err.Error())
	}

	return nil
}
