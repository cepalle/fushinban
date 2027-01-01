// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bufio"
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/store/memory"
	"github.com/cepalle/fushinban/internal/wire/ber"
)

type fixedAssets []CollectedAsset

func (a fixedAssets) Collect(context.Context, domain.CollectorSource, Credentials) ([]CollectedAsset, error) {
	return a, nil
}

var csvSource = domain.CollectorSource{Name: "cmdb", SourceType: "csv"}

func syncOnce(t *testing.T, files map[string]string, rules []domain.DiscoveryRule, assets ...CollectedAsset) SyncOutcome {
	t.Helper()
	out, err := SyncSource(t.Context(), csvSource, fixedAssets(assets), files, rules, "")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSyncSource_LeavesObjectsOfOthersAlone(t *testing.T) {
	files := map[string]string{
		"hosts.cfg": "define host {\n    host_name web-1\n    address 10.0.0.1\n}\ndefine contact {\n    contact_name alice\n}\n",
	}
	out := syncOnce(t, files, nil,
		CollectedAsset{HostName: "web-1", Address: "10.0.0.9", OS: "linux"},
		CollectedAsset{HostName: "other-name", Address: "10.0.0.1"},
		CollectedAsset{Kind: "contact", HostName: "alice", Email: "alice@example.com"},
	)
	if out.Draft != nil || out.Run.AddedCount+out.Run.ChangedCount != 0 {
		t.Fatalf("objects written by hand are proposed again: %+v", out.Draft)
	}
}

func TestSyncSource_ChangesItsHostWhereItLives(t *testing.T) {
	files := map[string]string{
		"moved.cfg": "define host {\n    host_name web-1\n    address 10.0.0.1\n    _FUSHINBAN_SOURCE cmdb\n}\n",
	}
	out := syncOnce(t, files, nil, CollectedAsset{HostName: "web-1", Address: "10.0.0.9"})
	if out.Draft == nil || len(out.Draft.Changes) != 1 || out.Draft.Changes[0].Path != "moved.cfg" {
		t.Fatalf("draft = %+v, want one change of moved.cfg", out.Draft)
	}
	if out = syncOnce(t, files, nil); out.Run.MissingCount != 1 {
		t.Fatalf("missing = %d, want 1 for a host of the source in another file", out.Run.MissingCount)
	}
}

func TestSyncSource_RefusesAConfigurationItCannotRead(t *testing.T) {
	files := map[string]string{"hosts.cfg": "define host {\n    host_name web-1\n"}
	out, err := SyncSource(t.Context(), csvSource, fixedAssets{{HostName: "web-1"}}, files, nil, "")
	if err == nil || out.Draft != nil || out.Run.Status != "error" {
		t.Fatalf("err = %v, outcome = %+v, want an error and no draft", err, out)
	}
}

func TestSyncSource_ProposesServicesThatValidate(t *testing.T) {
	files := map[string]string{}
	rules := []domain.DiscoveryRule{{Name: "ssh", MatchesPorts: []int{22}, AddServices: []string{"SSH", "Web"}}}
	out := syncOnce(t, files, rules, CollectedAsset{HostName: "web-1", Address: "10.0.0.1", OpenPorts: []int{22, 80}})
	raw, err := config.ParseFiles(map[string]string{out.ProposedPath: out.ProposedCfg})
	if err != nil {
		t.Fatal(err)
	}
	compiled, val, err := config.Compile(raw)
	if err != nil || !val.Valid {
		t.Fatalf("the proposal is not valid: %v %+v\n%s", err, val.Errors, out.ProposedCfg)
	}
	if len(compiled.Services) != 2 {
		t.Fatalf("services = %d, want 2\n%s", len(compiled.Services), out.ProposedCfg)
	}
	files[out.ProposedPath] = out.ProposedCfg
	if again := syncOnce(t, files, rules, CollectedAsset{HostName: "web-1", Address: "10.0.0.1", OpenPorts: []int{22, 80}}); again.Draft != nil {
		t.Fatalf("a second run proposes again:\n%s", again.Diff)
	}
}

func TestSaveDraft_OneOpenDraftPerSource(t *testing.T) {
	st := memory.New()
	defer st.Close()
	files := map[string]string{}
	run := func(assets ...CollectedAsset) SyncOutcome {
		t.Helper()
		out := syncOnce(t, files, nil, assets...)
		if err := SaveDraft(t.Context(), st, csvSource.Name, &out); err != nil {
			t.Fatal(err)
		}
		if out.Draft != nil && out.Run.DraftID != out.Draft.ID {
			t.Fatalf("the run names draft %q, not %q", out.Run.DraftID, out.Draft.ID)
		}
		return out
	}
	a, b, c := CollectedAsset{HostName: "a"}, CollectedAsset{HostName: "b"}, CollectedAsset{HostName: "c"}

	first := run(a)
	if got := first.Draft.Changes[0].ExpectedSHA256; got != domain.NoFileSHA256 {
		t.Fatalf("expected checksum of a new file = %q", got)
	}
	if again := run(a); again.Draft.ID != first.Draft.ID {
		t.Fatal("the same proposal makes a second draft")
	}
	second := run(a, b)
	if d, err := st.GetConfigDraft(t.Context(), first.Draft.ID); err != nil || d.Status != "discarded" {
		t.Fatalf("first draft = %+v, %v, want it discarded", d, err)
	}

	// A submitted draft is someone's work: it stays.
	submitted := *second.Draft
	submitted.Status = "pending_review"
	if _, err := st.SaveConfigDraft(t.Context(), submitted); err != nil {
		t.Fatal(err)
	}
	third := run(a, b, c)
	if d, err := st.GetConfigDraft(t.Context(), second.Draft.ID); err != nil || d.Status != "pending_review" {
		t.Fatalf("submitted draft = %+v, %v, want it kept", d, err)
	}

	files[third.ProposedPath] = third.ProposedCfg
	next := run(a, b, c, CollectedAsset{HostName: "d"})
	if got := next.Draft.Changes[0].ExpectedSHA256; len(got) != 64 {
		t.Fatalf("expected checksum of an existing file = %q", got)
	}
}

func TestParseCloudInventory_TagsOfEveryProvider(t *testing.T) {
	for name, tc := range map[string]struct{ body, host, addr, label string }{
		"azure": {`{"value":[{"id":"/vm/1","name":"az-1","location":"westeurope","private_ip":"10.0.0.1","tags":{"env":"prod"}}]}`, "az-1", "10.0.0.1", "env=prod"},
		"gcp": {`{"items":{"zones/b":{"instances":[{"id":"7","name":"gcp-1","tags":{"items":["web"],"fingerprint":"x"},"networkInterfaces":[{"networkIP":"10.0.0.2"}]}]},"zones/c":{"warning":{}}}}`,
			"gcp-1", "10.0.0.2", "web"},
		"aws":      {`{"Reservations":[{"Instances":[{"InstanceId":"i-1","PrivateIpAddress":"10.0.0.3","Tags":[{"Key":"Name","Value":"aws-1"},{"Key":"env","Value":"dev"}]}]}]}`, "aws-1", "10.0.0.3", "env=dev"},
		"scaleway": {`{"servers":[{"id":"s","name":"scw-1","tags":["db"],"public_ip":{"address":"51.0.0.1"},"private_ip":null}]}`, "scw-1", "51.0.0.1", "db"},
		"ovh":      {`[{"id":12,"name":"ovh-1","address":"10.0.0.4","tags":["edge"]}]`, "ovh-1", "10.0.0.4", "edge"},
	} {
		assets, err := parseCloudInventoryPayload(name, "", []byte(tc.body))
		if err != nil || len(assets) != 1 {
			t.Errorf("%s: %d assets, %v", name, len(assets), err)
			continue
		}
		labels := "," + strings.Join(collectAssetLabels(assets[0]), ",") + ","
		if assets[0].HostName != tc.host || assets[0].Address != tc.addr || !strings.Contains(labels, ","+tc.label+",") {
			t.Errorf("%s: asset = %+v, labels %s", name, assets[0], labels)
		}
	}
	for _, body := range []string{`{"value":[{"name":5}]}`, `{"error":"token expired"}`} {
		if assets, err := parseCloudInventoryPayload("azure", "", []byte(body)); err == nil {
			t.Errorf("%s is read as %d assets, want an error", body, len(assets))
		}
	}
}

func ldapAnswer(op byte, val []byte, controls ...byte) []byte {
	msg := append(ber.EncodeInt(1), ber.EncodeTLV(op, val)...)
	return ber.EncodeTLV(ber.TagSequence, append(msg, controls...))
}

func ldapCode(code byte) []byte {
	return append(ber.EncodeTLV(0x0a, []byte{code}), append(berOctet(""), berOctet("reason")...)...)
}

func ldapComputer(name string) []byte {
	attr := func(k, v string) []byte {
		return ber.EncodeTLV(ber.TagSequence, append(berOctet(k), ber.EncodeTLV(0x31, berOctet(v))...))
	}
	attrs := append(attr("cn", name), attr("dNSHostName", name+".example.com")...)
	return ldapAnswer(0x64, append(berOctet("cn="+name), ber.EncodeTLV(ber.TagSequence, attrs)...))
}

// collectLDAP runs the collector against a server that gives answers[i] to the i-th request, in small
// writes so that an answer never arrives in a single read.
func collectLDAP(t *testing.T, answers ...[]byte) ([]CollectedAsset, [][]byte, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	requests := make(chan [][]byte, 1)
	go func() {
		var got [][]byte
		defer func() { requests <- got }()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		in := bufio.NewReader(conn)
		for _, answer := range answers {
			_, _, controls, err := ldapReadMessage(in)
			if err != nil {
				return
			}
			got = append(got, controls)
			for len(answer) > 0 {
				n := min(700, len(answer))
				if _, err := conn.Write(answer[:n]); err != nil {
					return
				}
				answer = answer[n:]
			}
		}
		_, _ = io.Copy(io.Discard, in)
	}()
	src := domain.CollectorSource{Name: "ad", Address: "ldap://" + ln.Addr().String(), Options: map[string]string{"base_dn": "dc=example"}}
	reg := NewDefaultRegistry(netguard.Policy{AllowLoopback: true})
	defer reg.Close()
	assets, err := (&ldapInventoryCollector{reg: reg}).Collect(t.Context(), src, Credentials{Username: "u", Password: "p"})
	return assets, <-requests, err
}

func TestLDAP_ReadsEveryPageAndReportsRefusals(t *testing.T) {
	bindOK := ldapAnswer(0x61, ldapCode(0))
	var page1 []byte
	for i := range 300 {
		page1 = append(page1, ldapComputer("pc-"+strings.Repeat("x", i%40)+string(rune('a'+i%26)))...)
	}
	cookie := ber.EncodeTLV(0xa0, ber.EncodeTLV(ber.TagSequence, append(berOctet(ldapPagedResultsOID),
		ber.EncodeTLV(ber.TagOctetString, ber.EncodeTLV(ber.TagSequence, append(ber.EncodeInt(0), berOctet("next")...)))...)))
	page1 = append(page1, ldapAnswer(0x65, ldapCode(0), cookie...)...)
	page2 := append(ldapComputer("last"), ldapAnswer(0x65, ldapCode(0))...)

	assets, requests, err := collectLDAP(t, bindOK, page1, page2)
	if err != nil || len(assets) != 301 || assets[300].HostName != "last" {
		t.Fatalf("%d assets, %v, want 301", len(assets), err)
	}
	if got := ldapPageCookie(requests[2]); string(got) != "next" {
		t.Fatalf("the second page is asked with cookie %q", got)
	}

	if _, _, err := collectLDAP(t, ldapAnswer(0x61, ldapCode(49))); err == nil || !strings.Contains(err.Error(), "invalidCredentials") {
		t.Errorf("a refused password gives %v", err)
	}
	partial := append(ldapComputer("one"), ldapAnswer(0x65, ldapCode(4))...)
	if assets, _, err := collectLDAP(t, bindOK, partial); err == nil || len(assets) != 0 {
		t.Errorf("a truncated answer gives %d assets and %v, want an error", len(assets), err)
	}
}

func TestSyncSource_DoesNotChangeItsInput(t *testing.T) {
	files := map[string]string{"sources/cmdb.cfg": "define host {\n    host_name a\n    address a\n}\n"}
	before := maps.Clone(files)
	syncOnce(t, files, nil, CollectedAsset{HostName: "a", OS: "linux"}, CollectedAsset{HostName: "b"})
	if !maps.Equal(files, before) {
		t.Fatal("the run changed the files it was given")
	}
}

func TestLDAP_ContextCancellationUnblocksRead(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	doneSrv := make(chan struct{})
	go func() {
		defer close(doneSrv)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		in := bufio.NewReader(conn)
		// Read bind request and reply OK, then stall on search without sending anything.
		if _, _, _, err := ldapReadMessage(in); err != nil {
			return
		}
		_, _ = conn.Write(ldapAnswer(0x61, ldapCode(0)))
		_, _ = io.Copy(io.Discard, in)
	}()

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()

	src := domain.CollectorSource{
		Name:    "ad-stall",
		Address: "ldap://" + ln.Addr().String(),
		Options: map[string]string{"base_dn": "dc=example"},
	}
	reg := NewDefaultRegistry(netguard.Policy{AllowLoopback: true})
	defer reg.Close()

	start := time.Now()
	_, err = (&ldapInventoryCollector{reg: reg}).Collect(ctx, src, Credentials{Username: "u", Password: "p"})
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("LDAP Collect took %v to unblock after cancel", elapsed)
	}
	_ = ln.Close()
	<-doneSrv
}
