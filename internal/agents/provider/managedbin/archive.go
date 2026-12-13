package managedbin

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
)

// UnpackMember extracts the first regular file whose path matches from a
// tar.gz or zip download into dest, or renames a bare executable into
// place. For release archives that carry one CLI binary.
func UnpackMember(downloaded, dest string, match func(name string) bool) error {
	f, err := os.Open(downloaded)
	if err != nil {
		return err
	}
	defer f.Close()
	var head [2]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	switch {
	case head[0] == 0x1f && head[1] == 0x8b:
		return untarMember(f, dest, match)
	case head[0] == 'P' && head[1] == 'K':
		st, err := f.Stat()
		if err != nil {
			return err
		}
		return unzipMember(f, st.Size(), dest, match)
	}
	return errors.New("unknown archive format")
}

func writeMember(r io.Reader, dest string) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(r, MaxDownloadBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > MaxDownloadBytes {
		err = errors.New("archive member exceeds the size limit")
	}
	return err
}

func untarMember(r io.Reader, dest string, match func(string) bool) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("archive has no matching executable")
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg && match(hdr.Name) {
			return writeMember(tr, dest)
		}
	}
}

func unzipMember(r io.ReaderAt, size int64, dest string, match func(string) bool) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	for _, zf := range zr.File {
		if !zf.FileInfo().IsDir() && match(zf.Name) {
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			return writeMember(rc, dest)
		}
	}
	return fmt.Errorf("archive has no matching executable")
}
