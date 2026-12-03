// Package asndb looks up IP addresses in local MaxMind ASN databases.
package asndb

import (
	"fmt"
	"net/netip"
	"strconv"

	"github.com/oschwald/maxminddb-golang/v2"
)

// Reader provides concurrent ASN lookups on a verified database.
type Reader struct {
	db *maxminddb.Reader
}

// Open maps the database and validates its edition and contents.
func Open(path string) (*Reader, error) {
	db, err := maxminddb.Open(path)
	if err != nil {
		return nil, err
	}
	switch db.Metadata.DatabaseType {
	case "GeoLite2-ASN", "GeoIP2-ASN":
		err = db.Verify()
	default:
		err = fmt.Errorf("unexpected database type %q", db.Metadata.DatabaseType)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("validate ASN database %q: %w", path, err)
	}
	return &Reader{db: db}, nil
}

// Lookup returns the ASN and organization, or empty labels for an unknown ASN.
func (r *Reader) Lookup(ip netip.Addr) (asn string, organization string, err error) {
	ip = ip.Unmap()
	if !ip.IsValid() || (ip.Is6() && r.db.Metadata.IPVersion == 4) {
		return "", "", nil
	}
	var record struct {
		Number       uint32 `maxminddb:"autonomous_system_number"`
		Organization string `maxminddb:"autonomous_system_organization"`
	}
	if err := r.db.Lookup(ip).Decode(&record); err != nil {
		return "", "", err
	}
	if record.Number == 0 {
		return "", "", nil
	}
	return "AS" + strconv.FormatUint(uint64(record.Number), 10), record.Organization, nil
}

// Close releases the mapping after all lookups have finished.
func (r *Reader) Close() error {
	return r.db.Close()
}
