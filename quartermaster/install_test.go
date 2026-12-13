package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// fakeHost stands in for systemd and the processes it runs. A restart starts a
// "process" that runs whatever binary is at the system's path at that moment.
type fakeHost struct {
	in       *installer
	enable   map[string]bool
	nextPID  int
	running  map[string]int
	images   map[int]string
	restarts []string
	later    []string
	crashing map[string]bool // its process is replaced every time it is looked at
	deaf     map[string]bool // never serves
}

func (f *fakeHost) enabled(name string) bool { return f.enable[name] }

func (f *fakeHost) start(name string) {
	f.nextPID++
	sum, _, _ := hashFile(f.in.binPath(name))
	f.images[f.nextPID] = sum
	f.running[name] = f.nextPID
}

func (f *fakeHost) restart(_ context.Context, name string) error {
	f.restarts = append(f.restarts, name)
	f.start(name)
	return nil
}

func (f *fakeHost) restartLater(name string) error {
	f.later = append(f.later, name)
	return nil
}

func (f *fakeHost) mainPID(name string) (int, error) {
	if f.crashing[name] {
		f.start(name)
	}
	return f.running[name], nil
}

func (f *fakeHost) exeHash(pid int) (string, error) { return f.images[pid], nil }

func (f *fakeHost) listening(ctx context.Context, name string) error {
	if f.deaf[name] {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

// bench is a host with some binaries installed and a release server.
type bench struct {
	t       *testing.T
	in      *installer
	host    *fakeHost
	release string // the release tree the server serves
	server  *httptest.Server
}

// newBench installs the given binaries on a host, enables the named systems,
// and serves a release tree.
func newBench(t *testing.T, installed, release map[string]string, enabled ...string) *bench {
	t.Helper()
	hostDir := stage(t, installed)
	releaseDir := stage(t, release)
	server := httptest.NewServer(http.FileServer(http.Dir(releaseDir)))
	t.Cleanup(server.Close)

	host := &fakeHost{enable: map[string]bool{}, running: map[string]int{}, images: map[int]string{},
		crashing: map[string]bool{}, deaf: map[string]bool{}}
	for _, n := range enabled {
		host.enable[n] = true
	}
	in := &installer{
		dir:       hostDir,
		suffix:    "_rpi64",
		self:      "quartermaster",
		client:    server.Client(),
		sup:       host,
		exeHash:   host.exeHash,
		listening: host.listening,
		verifyFor: 50 * time.Millisecond,
		settleFor: time.Millisecond,
		statePath: filepath.Join(t.TempDir(), statePath),
	}
	host.in = in
	for n := range installed {
		host.start(n)
	}
	return &bench{t: t, in: in, host: host, release: releaseDir, server: server}
}

// manifest lists the release tree, issued at the given time.
func (b *bench) manifest(issued time.Time) (*Manifest, *url.URL) {
	b.t.Helper()
	m, err := buildManifest(b.release, "_rpi64", issued.Format("15:04:05"), "", issued)
	if err != nil {
		b.t.Fatal(err)
	}
	base, _ := url.Parse(b.server.URL + "/manifest.json")
	return m, base
}

func (b *bench) content(name, suffix string) string {
	b.t.Helper()
	data, err := os.ReadFile(b.in.binPath(name) + suffix)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(data)
}

func (b *bench) noDownloadsLeft() {
	b.t.Helper()
	matches, _ := filepath.Glob(filepath.Join(b.in.dir, "*", "*.new"))
	if len(matches) > 0 {
		b.t.Fatalf("downloads left behind: %v", matches)
	}
}

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func TestInstallsWhatChangedInOrder(t *testing.T) {
	b := newBench(t,
		map[string]string{"thermostat": "old t", "collector": "same", "esr": "old r", "maitreD": "old m", "painter": "old p"},
		map[string]string{"thermostat": "new t", "collector": "same", "esr": "new r", "maitreD": "new m", "painter": "new p", "parallax": "new x"},
		"maitreD", "esr", "collector", "thermostat", "parallax")
	m, base := b.manifest(t0)

	if err := b.in.apply(context.Background(), m, base); err != nil {
		t.Fatal(err)
	}
	if want := []string{"thermostat", "esr", "maitreD"}; !slices.Equal(b.host.restarts, want) {
		t.Fatalf("restarted %v, want %v", b.host.restarts, want)
	}
	for name, want := range map[string]string{"thermostat": "new t", "esr": "new r", "maitreD": "new m", "collector": "same", "painter": "old p"} {
		if got := b.content(name, ""); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	if got := b.content("thermostat", ".previous"); got != "old t" {
		t.Errorf("the previous thermostat is %q", got)
	}
	if !b.in.st.Applied.Equal(t0) || b.in.st.Release != m.Release {
		t.Errorf("state %+v", b.in.st)
	}
	b.noDownloadsLeft()

	// The same manifest again changes nothing.
	b.host.restarts = nil
	if err := b.in.apply(context.Background(), m, base); err != nil || len(b.host.restarts) > 0 {
		t.Fatalf("a second pass: %v, restarted %v", err, b.host.restarts)
	}
}

func TestRollsBackASystemThatDoesNotComeUp(t *testing.T) {
	b := newBench(t,
		map[string]string{"thermostat": "old t", "esr": "old r", "maitreD": "old m"},
		map[string]string{"thermostat": "new t", "esr": "new r", "maitreD": "new m"},
		"thermostat", "esr", "maitreD")
	b.host.deaf["esr"] = true
	m, base := b.manifest(t0)

	err := b.in.apply(context.Background(), m, base)
	var failure *installFailure
	if !errors.As(err, &failure) || failure.system != "esr" {
		t.Fatalf("got %v, want a failure of esr", err)
	}
	if want := []string{"thermostat", "esr", "esr"}; !slices.Equal(b.host.restarts, want) {
		t.Fatalf("restarted %v, want %v", b.host.restarts, want)
	}
	if b.content("esr", "") != "old r" || b.content("thermostat", "") != "new t" || b.content("maitreD", "") != "old m" {
		t.Fatal("after the rollback the binaries are not: thermostat new, esr old, maitreD untouched")
	}
	if pid := b.host.running["esr"]; b.host.images[pid] == "" {
		t.Fatal("the restored esr is not running")
	}
	b.noDownloadsLeft()
	if !b.in.st.Failed.Equal(t0) {
		t.Fatalf("the failure is not remembered: %+v", b.in.st)
	}

	// Not tried again: that would restart the registrar every check.
	b.host.restarts = nil
	if err := b.in.apply(context.Background(), m, base); !errors.As(err, &failure) || len(b.host.restarts) > 0 {
		t.Fatalf("the failed release again: %v, restarted %v", err, b.host.restarts)
	}

	// A newer release is.
	b.host.deaf["esr"] = false
	m2, _ := b.manifest(t0.Add(time.Hour))
	if err := b.in.apply(context.Background(), m2, base); err != nil {
		t.Fatal(err)
	}
	if want := []string{"esr", "maitreD"}; !slices.Equal(b.host.restarts, want) {
		t.Fatalf("restarted %v, want %v", b.host.restarts, want)
	}
	if !b.in.st.Failed.IsZero() {
		t.Fatal("the old failure outlived a successful release")
	}
}

func TestRollsBackASystemThatKeepsRestarting(t *testing.T) {
	b := newBench(t, map[string]string{"thermostat": "old"}, map[string]string{"thermostat": "new"}, "thermostat")
	b.host.crashing["thermostat"] = true
	m, base := b.manifest(t0)
	var failure *installFailure
	if err := b.in.apply(context.Background(), m, base); !errors.As(err, &failure) {
		t.Fatalf("got %v, want a failure", err)
	}
	if b.content("thermostat", "") != "old" {
		t.Fatal("a crashing binary was left in place")
	}
}

func TestABadDownloadChangesNothing(t *testing.T) {
	b := newBench(t,
		map[string]string{"thermostat": "old t", "esr": "old r"},
		map[string]string{"thermostat": "new t", "esr": "new r"},
		"thermostat", "esr")
	m, base := b.manifest(t0)
	// The server now serves something other than what was signed.
	os.WriteFile(filepath.Join(b.release, "esr", "esr_rpi64"), []byte("new R"), 0o755)

	err := b.in.apply(context.Background(), m, base)
	var failure *installFailure
	if err == nil || errors.As(err, &failure) || errors.Is(err, errRefused) {
		t.Fatalf("got %v, want a fault to retry", err)
	}
	if len(b.host.restarts) > 0 || b.content("thermostat", "") != "old t" || b.content("esr", "") != "old r" {
		t.Fatal("a release that did not download completely was partly installed")
	}
	b.noDownloadsLeft()
	if !b.in.st.Failed.IsZero() {
		t.Fatal("a download fault was recorded as a failed release, which is never retried")
	}
}

func TestAnOlderReleaseIsNotReinstalled(t *testing.T) {
	b := newBench(t, map[string]string{"thermostat": "old"}, map[string]string{"thermostat": "new"}, "thermostat")
	m, base := b.manifest(t0.Add(time.Hour))
	if err := b.in.apply(context.Background(), m, base); err != nil {
		t.Fatal(err)
	}
	old, _ := b.manifest(t0)
	if err := b.in.apply(context.Background(), old, base); !errors.Is(err, errRefused) {
		t.Fatalf("an older manifest: got %v", err)
	}
}

func TestStateSurvivesARestart(t *testing.T) {
	b := newBench(t, map[string]string{"thermostat": "old"}, map[string]string{"thermostat": "new"}, "thermostat")
	m, base := b.manifest(t0)
	if err := b.in.apply(context.Background(), m, base); err != nil {
		t.Fatal(err)
	}
	again := &installer{statePath: b.in.statePath}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if !again.st.Applied.Equal(t0) || again.st.Release != m.Release {
		t.Fatalf("read back %+v", again.st)
	}
}

// selfBench updates a thermostat and the quartermaster, which ends with the
// quartermaster asking to be restarted.
func selfBench(t *testing.T) (*bench, *Manifest) {
	b := newBench(t,
		map[string]string{"thermostat": "old t", "quartermaster": "old q"},
		map[string]string{"thermostat": "new t", "quartermaster": "new q"},
		"thermostat", "quartermaster")
	m, base := b.manifest(t0)
	if err := b.in.apply(context.Background(), m, base); !errors.Is(err, errRestartingSelf) {
		t.Fatalf("got %v, want a restart into the new quartermaster", err)
	}
	if !slices.Equal(b.host.restarts, []string{"thermostat"}) || !slices.Equal(b.host.later, []string{"quartermaster"}) {
		t.Fatalf("restarted %v, later %v", b.host.restarts, b.host.later)
	}
	if b.content("quartermaster", "") != "new q" || b.content("quartermaster", ".previous") != "old q" {
		t.Fatal("the new quartermaster is not in place with the previous kept")
	}
	if b.in.st.Self == nil || !b.in.st.Applied.IsZero() {
		t.Fatalf("state before the restart: %+v", b.in.st)
	}
	return b, m
}

// restarted is the installer as a freshly started process sees it.
func (b *bench) restarted() *installer {
	in := *b.in
	in.st = state{}
	if err := in.load(); err != nil {
		b.t.Fatal(err)
	}
	return &in
}

func TestSelfUpdateThatHolds(t *testing.T) {
	b, m := selfBench(t)
	newProcess := b.restarted()
	sum, _, _ := hashFile(b.in.binPath("quartermaster"))
	if err := newProcess.finishSelfUpdate(context.Background(), sum); err != nil {
		t.Fatal(err)
	}
	if newProcess.st.Self != nil || !newProcess.st.Applied.Equal(m.Issued) {
		t.Fatalf("state after: %+v", newProcess.st)
	}
	if _, err := os.Stat(b.in.binPath("quartermaster") + ".previous"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the previous quartermaster was kept, and systemd's rollback unit would put it back on any later crash")
	}
}

func TestSelfUpdateThatDoesNotComeUp(t *testing.T) {
	b, m := selfBench(t)
	b.host.deaf["quartermaster"] = true
	newProcess := b.restarted()
	sum, _, _ := hashFile(b.in.binPath("quartermaster"))
	if err := newProcess.finishSelfUpdate(context.Background(), sum); !errors.Is(err, errSelfRolledBack) {
		t.Fatalf("got %v, want the new quartermaster to restore the old", err)
	}
	if b.content("quartermaster", "") != "old q" {
		t.Fatal("the previous quartermaster is not back")
	}

	// systemd starts the previous one, which records the failure.
	oldProcess := b.restarted()
	oldSum, _, _ := hashFile(b.in.binPath("quartermaster"))
	var failure *installFailure
	if err := oldProcess.finishSelfUpdate(context.Background(), oldSum); !errors.As(err, &failure) {
		t.Fatalf("got %v, want the failure recorded", err)
	}
	if oldProcess.st.Self != nil || !oldProcess.st.Failed.Equal(m.Issued) {
		t.Fatalf("state after: %+v", oldProcess.st)
	}
}

func TestFetchBelievesOnlyTheKey(t *testing.T) {
	pub, priv := newKey(t)
	_, otherPriv := newKey(t)
	m, err := buildManifest(stage(t, map[string]string{"esr": "x"}), "_rpi64", "1", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	body, sig, _ := signManifest(m, priv)
	_, forged, _ := signManifest(m, otherPriv)

	serve := func(sig []byte) string {
		mux := http.NewServeMux()
		mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, _ *http.Request) { w.Write(body) })
		mux.HandleFunc("/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) { w.Write(sig) })
		s := httptest.NewServer(mux)
		t.Cleanup(s.Close)
		return s.URL + "/manifest.json"
	}
	in := &installer{client: http.DefaultClient}
	if _, _, err := in.fetch(context.Background(), serve(sig), pub); err != nil {
		t.Fatalf("a properly signed manifest: %v", err)
	}
	if _, _, err := in.fetch(context.Background(), serve(forged), pub); !errors.Is(err, errRefused) {
		t.Fatalf("a manifest signed with another key: got %v", err)
	}
}

func TestServingAddress(t *testing.T) {
	dir := t.TempDir()
	write := func(name, ca string) {
		os.MkdirAll(filepath.Join(dir, name), 0o755)
		conf := `{"protocolsNports": {"http": 20105, "https": 30105},
			"coreSystems": [{"coreSystem": "ca", "url": "` + ca + `"}]}`
		os.WriteFile(filepath.Join(dir, name, "systemconfig.json"), []byte(conf), 0o644)
	}
	write("certified", "http://127.0.0.1:20100/ca/certification")
	write("open", "")
	write("ca", "http://127.0.0.1:20100/ca/certification")
	for name, want := range map[string]string{"certified": "127.0.0.1:30105", "open": "127.0.0.1:20105", "ca": "127.0.0.1:20105"} {
		got, err := servingAddress(dir, name)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
}
