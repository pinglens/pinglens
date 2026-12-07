package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
	"github.com/pinglens/pinglens/internal/traceroute"
)

func TestASNFileReload(t *testing.T) {
	const cidr = "8.8.4.0/24"
	addr := netip.MustParseAddr("8.8.4.4")
	resolver := &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("DNS unavailable")
	}}
	names := traceroute.NewHopNames(resolver, time.Hour, traceroute.CymruConfig{DisableFallback: true})
	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	f := &asnFile{path: path, names: names}
	t.Cleanup(f.close)
	logger := slog.New(slog.DiscardHandler)
	refresh := func(want string) {
		t.Helper()
		f.refresh(logger)
		if hop, _ := names.Get(addr); hop.ASName != want {
			t.Fatalf("AS name = %q, want %q", hop.ASName, want)
		}
	}
	publish := func(org string) {
		t.Helper()
		tree, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: "GeoLite2-ASN", Description: map[string]string{"en": "test"}})
		if err != nil {
			t.Fatal(err)
		}
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.Insert(network, mmdbtype.Map{"autonomous_system_number": mmdbtype.Uint32(15169), "autonomous_system_organization": mmdbtype.String(org)}); err != nil {
			t.Fatal(err)
		}
		tmp, err := os.CreateTemp(filepath.Dir(path), "asn-*")
		if err != nil {
			t.Fatal(err)
		}
		_, err = tree.WriteTo(tmp)
		closeErr := tmp.Close()
		if err != nil || closeErr != nil {
			t.Fatal(errors.Join(err, closeErr))
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			t.Fatal(err)
		}
	}
	refresh("")
	publish("First")
	refresh("First")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	refresh("First")
	if err := os.WriteFile(path, []byte("incomplete download"), 0600); err != nil {
		t.Fatal(err)
	}
	refresh("First")
	publish("Second")
	refresh("Second")
}
