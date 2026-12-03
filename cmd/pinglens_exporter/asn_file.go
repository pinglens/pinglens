package main

import (
	"log/slog"
	"os"

	"github.com/pinglens/pinglens/internal/asndb"
	"github.com/pinglens/pinglens/internal/traceroute"
)

// asnFile follows atomic replacements of the configured database file.
type asnFile struct {
	path      string
	names     *traceroute.HopNames
	reader    *asndb.Reader
	loaded    os.FileInfo
	lastError string
}

func (f *asnFile) refresh(logger *slog.Logger) {
	info, err := os.Stat(f.path)
	if err == nil {
		if f.loaded != nil && os.SameFile(info, f.loaded) && info.Size() == f.loaded.Size() && info.ModTime().Equal(f.loaded.ModTime()) {
			f.lastError = ""
			return
		}
		var next *asndb.Reader
		next, err = asndb.Open(f.path)
		if err == nil {
			f.names.SetASNLookup(next.Lookup)
			if f.reader != nil {
				_ = f.reader.Close()
			}
			f.reader, f.loaded, f.lastError = next, info, ""
			logger.Info("loaded ASN database", "path", f.path)
			return
		}
	}
	if msg := err.Error(); msg != f.lastError {
		logger.Warn("load ASN database", "path", f.path, "usingPrevious", f.reader != nil, "err", err)
		f.lastError = msg
	}
}

func (f *asnFile) close() {
	if f.reader != nil {
		f.names.SetASNLookup(nil)
		_ = f.reader.Close()
	}
}
