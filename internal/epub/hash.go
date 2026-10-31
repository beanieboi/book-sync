// Package epub reads and rewrites EPUB files and computes the document hash
// the readers use to identify a book (ADR 0004, 0006).
package epub

import (
	"crypto/md5"
	"encoding/hex"
	"io"
	"os"
)

// PartialMD5 is KOReader's util.partialMD5: up to 1024 bytes read at offset
// 0 and at 1024 << 2i for i in 0..10, fed to MD5 until a read returns
// nothing. CrossPoint implements the same sampling.
func PartialMD5(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return partialMD5(f)
}

func partialMD5(r io.ReadSeeker) (string, error) {
	h := md5.New()
	buf := make([]byte, 1024)
	for i := -1; i <= 10; i++ {
		var off int64
		if i >= 0 {
			off = int64(1024) << (2 * i)
		}
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			return "", err
		}
		n, err := io.ReadFull(r, buf)
		if n == 0 {
			break
		}
		h.Write(buf[:n])
		if err != nil { // short read at the end of the file
			break
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// FilenameMD5 is CrossPoint's alternative document ID: the MD5 of the file's
// base name. Not supported for sync (ADR 0006), kept for the importer to
// recognise such hashes in a report.
func FilenameMD5(name string) string {
	sum := md5.Sum([]byte(name))
	return hex.EncodeToString(sum[:])
}
