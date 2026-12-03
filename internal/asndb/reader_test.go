package asndb

import (
	"bytes"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
)

func fixture(t *testing.T, edition string) string {
	t.Helper()
	tree, err := mmdbwriter.New(mmdbwriter.Options{
		DatabaseType:            edition,
		Description:             map[string]string{"en": "Synthetic test records"},
		BuildEpoch:              1,
		IncludeReservedNetworks: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		cidr   string
		record mmdbtype.Map
	}{
		{"192.0.2.0/24", mmdbtype.Map{"autonomous_system_number": mmdbtype.Uint32(64512), "autonomous_system_organization": mmdbtype.String("Test network")}},
		{"2001:db8::/32", mmdbtype.Map{"autonomous_system_number": mmdbtype.Uint32(4200000000)}},
		{"198.51.100.0/24", mmdbtype.Map{"autonomous_system_organization": mmdbtype.String("Unassigned")}},
	} {
		_, network, err := net.ParseCIDR(entry.cidr)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.Insert(network, entry.record); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if _, err := tree.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "asn.mmdb")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLookup(t *testing.T) {
	for _, edition := range []string{"GeoLite2-ASN", "GeoIP2-ASN"} {
		t.Run(edition, func(t *testing.T) {
			db, err := Open(fixture(t, edition))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, tc := range []struct{ ip, asn, org string }{
				{"192.0.2.1", "AS64512", "Test network"},
				{"::ffff:192.0.2.1", "AS64512", "Test network"},
				{"2001:db8::1", "AS4200000000", ""},
				{"198.51.100.1", "", ""},
				{"203.0.113.1", "", ""},
			} {
				asn, org, err := db.Lookup(netip.MustParseAddr(tc.ip))
				if err != nil || asn != tc.asn || org != tc.org {
					t.Errorf("Lookup(%s) = (%q, %q, %v), want (%q, %q, nil)", tc.ip, asn, org, err, tc.asn, tc.org)
				}
			}
		})
	}
}

func TestOpenRejectsWrongEdition(t *testing.T) {
	if db, err := Open(fixture(t, "GeoLite2-City")); err == nil {
		db.Close()
		t.Fatal("opened City database as ASN")
	}
}

func TestOpenRejectsCorruptTree(t *testing.T) {
	path := fixture(t, "GeoLite2-ASN")
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Two invalid 28-bit pointers replace the root, leaving metadata intact.
	if _, err := f.Write(bytes.Repeat([]byte{0xff}, 7)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(path); err == nil {
		db.Close()
		t.Fatal("opened database with corrupt search tree")
	}
}
