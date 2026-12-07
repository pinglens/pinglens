package traceroute

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestASNQuery(t *testing.T) {
	if got := asnQuery(netip.MustParseAddr("203.0.113.9")); got != "9.113.0.203.origin.asn.cymru.com" {
		t.Fatalf("unexpected IPv4 query: %s", got)
	}
	if got := asnQuery(netip.MustParseAddr("2001:db8::1")); got == "" || got[len(got)-21:] != "origin6.asn.cymru.com" {
		t.Fatalf("unexpected IPv6 query: %s", got)
	}
}

// privateHop has no public origin AS, so only its PTR is looked up.
var privateHop = netip.MustParseAddr("192.0.2.9")

const privatePTR = "9.2.0.192.in-addr.arpa."

func TestHopNamesLocalASNFallback(t *testing.T) {
	dns, names, _ := newTestHopNames(t)
	addr := netip.MustParseAddr("8.8.4.4")
	const origin = "4.4.8.8.origin.asn.cymru.com."
	dns.set("4.4.8.8.in-addr.arpa.", ptr("router.example.net."))
	dns.set(origin, txt("64501 | 8.8.4.0/24 | US | arin | 2023-12-28"))
	dns.set("AS64501.asn.cymru.com.", txt("64501 | US | arin | 2023-12-28 | DNS ORG"))
	dns.set("AS64502.asn.cymru.com.", txt("64502 | US | arin | 2023-12-28 | PARTIAL ORG"))

	setLocal := func(asn, org string) {
		names.SetASNLookup(func(netip.Addr) (string, string, error) { return asn, org, nil })
	}
	check := func(asn, org string, wantOriginQueries int) {
		t.Helper()
		got := lookup(t, names, addr)
		if want := (HopName{Host: "router.example.net", ASN: asn, ASName: org}); got != want {
			t.Fatalf("hop = %+v, want %+v", got, want)
		}
		if n := dns.queries(origin); n != wantOriginQueries {
			t.Fatalf("Cymru origin queries = %d, want %d", n, wantOriginQueries)
		}
	}
	setLocal("AS64500", "LOCAL ORG")
	check("AS64500", "LOCAL ORG", 0)
	if n := dns.queries("AS64500.asn.cymru.com."); n != 0 {
		t.Fatalf("queried Cymru for a known organization %d times", n)
	}
	setLocal("AS64502", "")
	check("AS64502", "PARTIAL ORG", 0)
	setLocal("", "")
	check("AS64501", "DNS ORG", 1)
	setLocal("AS64500", "UPDATED ORG")
	check("AS64500", "UPDATED ORG", 1)
}

func TestHopNamesWithoutCymruFallback(t *testing.T) {
	dns := newFakeDNS(t)
	addr := netip.MustParseAddr("8.8.4.4")
	dns.set("4.4.8.8.in-addr.arpa.", ptr("router.example.net."))
	dns.set("4.4.8.8.origin.asn.cymru.com.", txt("64500 | 8.8.4.0/24"))
	dns.set("AS64500.asn.cymru.com.", txt("64500 | US | arin | 2023-12-28 | DNS ORG"))
	names := NewHopNames(dns.resolver, time.Hour, CymruConfig{DisableFallback: true})
	check := func(asn, org string) {
		t.Helper()
		lookup(t, names, addr)
		got, settled := names.Get(addr)
		want := HopName{Host: "router.example.net", ASN: asn, ASName: org}
		if got != want || !settled {
			t.Fatalf("Get = %+v, settled %t; want %+v, settled", got, settled, want)
		}
	}
	check("", "")
	for _, record := range []struct{ asn, org string }{
		{"AS64500", "LOCAL ORG"}, {"AS64500", ""}, {"", ""},
	} {
		names.SetASNLookup(func(netip.Addr) (string, string, error) { return record.asn, record.org, nil })
		check(record.asn, record.org)
	}
	names.SetASNLookup(func(netip.Addr) (string, string, error) { return "", "", errors.New("invalid record") })
	check("", "")
	if got := names.Lookups(); got != (LookupStats{PTR: LookupResults{Success: 1}}) {
		t.Fatalf("lookups = %+v, want one PTR lookup only", got)
	}
}

// TestHopNamesAnswerExpiresAfterAnHour covers the original bug: a hop that
// keeps replying must not keep its answer cached beyond its lifetime.
func TestHopNamesAnswerExpiresAfterAnHour(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	dns.set(privatePTR, ptr("gw1.example.net."))
	if got := lookup(t, names, privateHop); got.Host != "gw1.example.net" {
		t.Fatalf("host = %q", got.Host)
	}

	dns.set(privatePTR, ptr("gw2.example.net."))
	for range 59 {
		clock.Advance(time.Minute)
		lookup(t, names, privateHop)
	}
	if n := dns.queries(privatePTR); n != 1 {
		t.Fatalf("queried %d times within the hour, want 1", n)
	}
	clock.Advance(time.Minute)
	if got := lookup(t, names, privateHop); got.Host != "gw2.example.net" {
		t.Fatalf("after an hour: host = %q, want the new answer", got.Host)
	}
}

func TestHopNamesMissingRecordRetriedAfterFiveMinutes(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	dns.nxdomain(privatePTR)
	lookup(t, names, privateHop)

	dns.set(privatePTR, ptr("new.example.net."))
	clock.Advance(missingLifetime - time.Second)
	if got := lookup(t, names, privateHop); got.Host != "" || dns.queries(privatePTR) != 1 {
		t.Fatalf("before 5m: host %q after %d queries, want the cached miss", got.Host, dns.queries(privatePTR))
	}
	clock.Advance(time.Second)
	if got := lookup(t, names, privateHop); got.Host != "new.example.net" {
		t.Fatalf("after 5m: host = %q, want the new record", got.Host)
	}
}

func TestHopNamesFailureBackoff(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	dns.set(privatePTR, ptr("gw1.example.net."))
	lookup(t, names, privateHop)

	dns.drop(privatePTR)
	clock.Advance(answerLifetime)
	lookup(t, names, privateHop)
	delays := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, delay := range delays {
		clock.Advance(delay - time.Second)
		if got := lookup(t, names, privateHop); got.Host != "gw1.example.net" || dns.queries(privatePTR) != i+2 {
			t.Fatalf("retry %d: stale host %q, queries %d before %s", i+1, got.Host, dns.queries(privatePTR), delay)
		}
		if i == len(delays)-1 {
			dns.set(privatePTR, ptr("gw2.example.net."))
		}
		clock.Advance(time.Second)
		got := lookup(t, names, privateHop)
		if dns.queries(privatePTR) != i+3 {
			t.Fatalf("retry %d: queries %d at %s, want %d", i+1, dns.queries(privatePTR), delay, i+3)
		}
		if i == len(delays)-1 && got.Host != "gw2.example.net" {
			t.Fatalf("after recovery: host = %q", got.Host)
		}
	}

	// Both a successful refresh and a definitive miss restart the backoff.
	dns.drop(privatePTR)
	clock.Advance(answerLifetime)
	lookup(t, names, privateHop)
	dns.nxdomain(privatePTR)
	clock.Advance(failureRetry)
	if got := lookup(t, names, privateHop); got.Host != "" {
		t.Fatalf("first retry after success: host = %q, want a miss", got.Host)
	}
	dns.drop(privatePTR)
	clock.Advance(missingLifetime)
	lookup(t, names, privateHop)
	dns.set(privatePTR, ptr("gw3.example.net."))
	clock.Advance(failureRetry)
	if got := lookup(t, names, privateHop); got.Host != "gw3.example.net" {
		t.Fatalf("first retry after a miss: host = %q", got.Host)
	}
}

func TestCymruRetryCeiling(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	const cap = 32 * time.Second
	names.cymru.MaxBackoff = cap
	names.jitter = func(d time.Duration) time.Duration { return d + d/5 }
	addr := netip.MustParseAddr("8.8.4.4")
	partial := netip.MustParseAddr("8.8.8.8")
	names.SetASNLookup(func(ip netip.Addr) (string, string, error) {
		if ip == partial {
			return "AS15169", "", nil
		}
		return "", "", nil
	})
	// No DNS replies: PTR's first retry is due at 36s, both Cymru retries at 32s.
	lookup(t, names, addr)
	lookup(t, names, partial)
	const origin, org, ptr = "4.4.8.8.origin.asn.cymru.com.", "AS15169.asn.cymru.com.", "4.4.8.8.in-addr.arpa."
	for i := 1; i <= 2; i++ {
		clock.Advance(cap - time.Second)
		lookup(t, names, addr)
		lookup(t, names, partial)
		if dns.queries(origin) != i || dns.queries(org) != i {
			t.Fatal("Cymru retried before its ceiling")
		}
		clock.Advance(time.Second)
		lookup(t, names, addr)
		lookup(t, names, partial)
		if dns.queries(origin) != i+1 || dns.queries(org) != i+1 {
			t.Fatal("expected both Cymru fields to retry at their ceiling")
		}
		if dns.queries(ptr) != i {
			t.Fatal("PTR followed the Cymru retry schedule")
		}
	}
}

func TestCymruDailyBackoffAndRecovery(t *testing.T) {
	const limit = 24 * time.Hour
	now := time.Unix(0, 0)
	rec := cachedLookup{}
	jitter := func(d time.Duration) time.Duration { return d + d/5 }
	for _, nominal := range []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute, 16 * time.Minute, 32 * time.Minute, 64 * time.Minute,
		128 * time.Minute, 256 * time.Minute, 512 * time.Minute, 1024 * time.Minute,
		limit, limit,
	} {
		rec.store("", context.DeadlineExceeded, now, limit, jitter)
		if wait, want := rec.retryAt.Sub(now), min(jitter(nominal), limit); wait != want {
			t.Fatalf("retry delay = %s, want %s", wait, want)
		}
		now = rec.retryAt
	}
	rec.store("", nil, now, limit, jitter)
	if wait := rec.retryAt.Sub(now); wait != jitter(5*time.Minute) {
		t.Fatalf("negative cache duration = %s", wait)
	}
	now = rec.retryAt
	rec.store("", context.DeadlineExceeded, now, limit, jitter)
	if wait := rec.retryAt.Sub(now); wait != jitter(30*time.Second) {
		t.Fatalf("first retry after definitive miss = %s", wait)
	}
}

// TestHopNamesASNChangeDropsOldDescription covers an address that moves to
// another AS: the old AS description must never be reported with the new
// ASN, even while the new description cannot be looked up.
func TestHopNamesASNChangeDropsOldDescription(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	addr := netip.MustParseAddr("8.8.4.4")
	const origin = "4.4.8.8.origin.asn.cymru.com."
	dns.nxdomain("4.4.8.8.in-addr.arpa.")
	dns.set(origin, txt("64500 | 8.8.4.0/24 | US | arin | 2023-12-28"))
	dns.set("AS64500.asn.cymru.com.", txt("64500 | US | arin | 2000-03-30 | OLD"))
	if got := lookup(t, names, addr); got.ASN != "AS64500" || got.ASName != "OLD" {
		t.Fatalf("first lookup = %+v", got)
	}

	dns.set(origin, txt("64501 | 8.8.4.0/24 | US | arin | 2023-12-28"))
	clock.Advance(answerLifetime)
	if got := lookup(t, names, addr); got.ASN != "AS64501" || got.ASName != "" {
		t.Fatalf("after the ASN changed = %+v, want AS64501 without a description", got)
	}
}

// TestHopNamesPrunesSharedASName covers an AS description whose hops all
// went idle: once pruned, a returning hop looks the description up again.
func TestHopNamesPrunesSharedASName(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	addr := netip.MustParseAddr("8.8.4.4")
	const asName = "AS15169.asn.cymru.com."
	dns.nxdomain("4.4.8.8.in-addr.arpa.")
	dns.set("4.4.8.8.origin.asn.cymru.com.", txt("15169 | 8.8.4.0/24 | US | arin | 2023-12-28"))
	dns.set(asName, txt("15169 | US | arin | 2000-03-30 | OLD NAME"))
	lookup(t, names, addr)

	clock.Advance(time.Hour + time.Minute)
	names.Prune()
	dns.set(asName, txt("15169 | US | arin | 2000-03-30 | NEW NAME"))
	if got := lookup(t, names, addr); got.ASName != "NEW NAME" || dns.queries(asName) != 2 {
		t.Fatalf("returning hop = %+v after %d AS-name queries, want NEW NAME and 2", got, dns.queries(asName))
	}
}

func TestHopNamesQueryEachASNameOnce(t *testing.T) {
	dns, names, _ := newTestHopNames(t)
	for _, addr := range []string{"8.8.8.8", "8.8.4.4"} {
		a := netip.MustParseAddr(addr).As4()
		dns.nxdomain(reverse4(a) + ".in-addr.arpa.")
		dns.set(reverse4(a)+".origin.asn.cymru.com.", txt("15169 | 8.8.0.0/16 | US | arin | 2023-12-28"))
	}
	// TXT data is arbitrary bytes; label values must be UTF-8.
	dns.set("AS15169.asn.cymru.com.", txt("15169 | US | arin | 2000-03-30 | GOOGLE \xff LLC"))

	for _, addr := range []string{"8.8.8.8", "8.8.4.4"} {
		if got := lookup(t, names, netip.MustParseAddr(addr)); got.ASN != "AS15169" || got.ASName != "GOOGLE \uFFFD LLC" {
			t.Fatalf("%s = %+v", addr, got)
		}
	}
	if n := dns.queries("AS15169.asn.cymru.com."); n != 1 {
		t.Fatalf("AS name queried %d times, want once per ASN", n)
	}
}

// TestHopNamesSettleAfterFailingFor90s covers a hop that replied once while
// every trace was starting, whose only PTR lookup timed out, and that then
// left the path, so nothing retries it: it is held back rather than exported
// with an empty name, settles unnamed settleAfter after the failure without
// another query, and a later reply and answer still name it.
func TestHopNamesSettleAfterFailingFor90s(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	exported := func() (HopName, bool) {
		var got HopName
		found := false
		names.Range(func(addr netip.Addr, name HopName) { got, found = name, addr == privateHop })
		return got, found
	}
	lookup(t, names, privateHop)
	clock.Advance(settleAfter - time.Second)
	if _, found := exported(); found || names.Pending() != 1 {
		t.Fatalf("before settleAfter: exported %v, pending %d; want held back", found, names.Pending())
	}
	clock.Advance(time.Second)
	if name, found := exported(); !found || name.Host != "" || names.Pending() != 0 {
		t.Fatalf("at settleAfter: exported %v as %+v, pending %d; want it unnamed", found, name, names.Pending())
	}
	if n := dns.queries(privatePTR); n != 1 {
		t.Fatalf("settling sent %d PTR queries, want only the first", n)
	}
	dns.set(privatePTR, ptr("gw1.example.net."))
	lookup(t, names, privateHop)
	if name, _ := exported(); name.Host != "gw1.example.net" {
		t.Fatalf("after the PTR answered: %+v", name)
	}
}

// TestHopNamesCountLookups covers counting each completed lookup by kind
// and result: a record is a success, NXDOMAIN is not_found, and a resolver
// that never answers is an error.
func TestHopNamesCountLookups(t *testing.T) {
	dns, names, clock := newTestHopNames(t)
	dns.set(privatePTR, ptr("gw1.example.net."))
	lookup(t, names, privateHop)

	// Origin AS found, its description unanswered.
	dns.nxdomain("4.4.8.8.in-addr.arpa.")
	dns.set("4.4.8.8.origin.asn.cymru.com.", txt("64500 | 8.8.4.0/24 | US | arin | 2023-12-28"))
	lookup(t, names, netip.MustParseAddr("8.8.4.4"))
	// No origin AS, so no description lookup.
	dns.nxdomain("8.8.8.8.in-addr.arpa.")
	dns.nxdomain("8.8.8.8.origin.asn.cymru.com.")
	lookup(t, names, netip.MustParseAddr("8.8.8.8"))

	dns.drop(privatePTR)
	clock.Advance(answerLifetime)
	lookup(t, names, privateHop)

	want := LookupStats{
		PTR:    LookupResults{Success: 1, NotFound: 2, Error: 1},
		ASN:    LookupResults{Success: 1, NotFound: 1},
		ASName: LookupResults{Error: 1},
	}
	if got := names.Lookups(); got != want {
		t.Fatalf("lookups = %+v, want %+v", got, want)
	}
	if n := names.Len(); n != 3 {
		t.Fatalf("cache holds %d addresses, want 3", n)
	}
}

func TestJitterLifetimeSpreadsWithinBounds(t *testing.T) {
	lo, hi := time.Duration(float64(time.Hour)*(1-lifetimeJitter)), time.Duration(float64(time.Hour)*(1+lifetimeJitter))
	minSeen, maxSeen := hi, lo
	for range 1000 {
		d := jitterLifetime(time.Hour)
		if d < lo || d >= hi {
			t.Fatalf("jitterLifetime(1h) = %s, outside [%s, %s)", d, lo, hi)
		}
		minSeen, maxSeen = min(minSeen, d), max(maxSeen, d)
	}
	// Lookups that finished together must come due across most of the
	// window, not in one minute.
	if maxSeen-minSeen < 20*time.Minute {
		t.Fatalf("1000 lifetimes span only %s..%s", minSeen, maxSeen)
	}
}

func newTestHopNames(t *testing.T) (*fakeDNS, *HopNames, *fakeClock) {
	t.Helper()
	previous := lookupTimeout
	lookupTimeout = 200 * time.Millisecond
	t.Cleanup(func() { lookupTimeout = previous })
	dns := newFakeDNS(t)
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	names := NewHopNames(dns.resolver, time.Hour, CymruConfig{MaxBackoff: time.Hour})
	names.now = clock.Now
	// Exact lifetimes keep the expiry tests on fixed boundaries.
	names.jitter = func(d time.Duration) time.Duration { return d }
	return dns, names, clock
}

// lookup calls Get, waits for every lookup it started, including an AS
// name lookup started by an ASN answer, and returns the fields then.
func lookup(t *testing.T, names *HopNames, addr netip.Addr) HopName {
	t.Helper()
	names.Get(addr)
	deadline := time.Now().Add(5 * time.Second)
	for busy(names) {
		if time.Now().After(deadline) {
			t.Fatalf("lookups for %s never finished", addr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	names.mu.Lock()
	defer names.mu.Unlock()
	name, _ := names.nameLocked(names.hops[addr], names.now())
	return name
}

func busy(names *HopNames) bool {
	names.mu.Lock()
	defer names.mu.Unlock()
	for _, entry := range names.hops {
		if entry.ptr.busy || entry.asn.busy {
			return true
		}
	}
	for _, entry := range names.asNames {
		if entry.name.busy {
			return true
		}
	}
	return false
}

func reverse4(a [4]byte) string {
	return netip.AddrFrom4([4]byte{a[3], a[2], a[1], a[0]}).String()
}

func ptr(name string) *dnsmessage.PTRResource {
	return &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(name)}
}

func txt(value string) *dnsmessage.TXTResource {
	return &dnsmessage.TXTResource{TXT: []string{value}}
}

// fakeDNS answers the records it holds, returns NXDOMAIN for names marked
// missing and silently drops every other query, like an unresponsive server.
type fakeDNS struct {
	resolver *net.Resolver

	mu      sync.Mutex
	records map[string]dnsmessage.ResourceBody
	missing map[string]bool
	counts  map[string]int
}

func newFakeDNS(t *testing.T) *fakeDNS {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakeDNS{records: map[string]dnsmessage.ResourceBody{}, missing: map[string]bool{}, counts: map[string]int{}}
	go f.serve(conn)
	f.resolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "udp", conn.LocalAddr().String())
		},
	}
	return f
}

func (f *fakeDNS) set(name string, body dnsmessage.ResourceBody) {
	f.mu.Lock()
	f.records[name] = body
	delete(f.missing, name)
	f.mu.Unlock()
}

func (f *fakeDNS) nxdomain(name string) {
	f.mu.Lock()
	delete(f.records, name)
	f.missing[name] = true
	f.mu.Unlock()
}

func (f *fakeDNS) drop(name string) {
	f.mu.Lock()
	delete(f.records, name)
	delete(f.missing, name)
	f.mu.Unlock()
}

func (f *fakeDNS) queries(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[name]
}

func (f *fakeDNS) serve(conn net.PacketConn) {
	buf := make([]byte, 512)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		var msg dnsmessage.Message
		if err := msg.Unpack(buf[:n]); err != nil || len(msg.Questions) != 1 {
			continue
		}
		question := msg.Questions[0]
		name := question.Name.String()
		f.mu.Lock()
		f.counts[name]++
		body, ok := f.records[name]
		missing := f.missing[name]
		f.mu.Unlock()
		msg.Header.Response = true
		switch {
		case missing:
			msg.Header.RCode = dnsmessage.RCodeNameError
		case ok && question.Type == recordType(body):
			msg.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: question.Name, Type: question.Type, Class: dnsmessage.ClassINET, TTL: 60},
				Body:   body,
			}}
		default:
			continue
		}
		packed, err := msg.Pack()
		if err != nil {
			continue
		}
		_, _ = conn.WriteTo(packed, from)
	}
}

func recordType(body dnsmessage.ResourceBody) dnsmessage.Type {
	switch body.(type) {
	case *dnsmessage.PTRResource:
		return dnsmessage.TypePTR
	case *dnsmessage.TXTResource:
		return dnsmessage.TypeTXT
	}
	panic("unsupported fake DNS record")
}
