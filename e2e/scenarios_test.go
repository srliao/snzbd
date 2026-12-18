//go:build e2e

package e2e

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil/promlint"
)

// rarRelease writes a random movie.mkv of size bytes into src, packs it as
// RAR volumes of vol, adds par2 recovery of pct percent when pct > 0, and
// removes the movie. It returns the movie.
func rarRelease(t *testing.T, src string, size int, vol string, pct int, rarArgs ...string) []byte {
	t.Helper()
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	movie := random(t, size)
	if err := os.WriteFile(filepath.Join(src, "movie.mkv"), movie, 0o644); err != nil {
		t.Fatal(err)
	}
	sh(t, src, "rar", append([]string{"a", "-m0", "-idq", "-v" + vol}, append(rarArgs, "release.rar", "movie.mkv")...)...)
	if err := os.Remove(filepath.Join(src, "movie.mkv")); err != nil {
		t.Fatal(err)
	}
	if pct > 0 {
		vols, err := filepath.Glob(filepath.Join(src, "release.part*.rar"))
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"create", "-q", "-q", "-r" + strconv.Itoa(pct), "release.par2"}
		for _, v := range vols {
			args = append(args, filepath.Base(v))
		}
		sh(t, src, "par2", args...)
	}
	return movie
}

func random(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func requireSame(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the source (%d vs %d bytes)", path, len(got), len(want))
	}
}

func TestCleanRARCompletes(t *testing.T) {
	work := t.TempDir()
	src := filepath.Join(work, "src")
	movie := rarRelease(t, src, 3<<20, "1m", 10)
	pv := startProvider(t, work, src)
	n := startNode(t, work, pv, 8)

	id := n.addFile("Clean.Movie.2026", release(t, src, served(t, src), nil))
	slot := n.waitHistory(id, time.Minute, "Completed", "Failed")
	if slot.Status != "Completed" {
		t.Fatalf("job %s: %+v", id, slot)
	}
	requireSame(t, filepath.Join(slot.Storage, "movie.mkv"), movie)
	n.requireTree("complete/default", "complete/default/Clean.Movie.2026", "complete/default/Clean.Movie.2026/movie.mkv")
}

func TestDamagedJobIsRepaired(t *testing.T) {
	work := t.TempDir()
	src := filepath.Join(work, "src")
	movie := rarRelease(t, src, 3<<20, "1m", 10)
	pv := startProvider(t, work, src)
	n := startNode(t, work, pv, 8)

	// One 128 KiB article of a 3 MiB release; 10% recovery covers it.
	lost := func(name string, seg int) bool { return name == "release.part2.rar" && seg == 3 }
	id := n.addFile("Damaged.Movie.2026", release(t, src, served(t, src), lost))
	slot := n.waitHistory(id, time.Minute, "Completed", "Failed")
	if slot.Status != "Completed" {
		t.Fatalf("job %s: %+v", id, slot)
	}
	requireSame(t, filepath.Join(slot.Storage, "movie.mkv"), movie)
	n.requireTree("complete/default", "complete/default/Damaged.Movie.2026", "complete/default/Damaged.Movie.2026/movie.mkv")

	var rep struct {
		ToolRuns []struct {
			Tool string   `json:"tool"`
			Args []string `json:"args"`
		} `json:"tool_runs"`
	}
	n.native(http.MethodGet, "/api/v1/jobs/"+id+"/report", nil, &rep)
	repaired := false
	for _, r := range rep.ToolRuns {
		repaired = repaired || (r.Tool == "par2" && len(r.Args) > 0 && r.Args[0] == "r")
	}
	if !repaired {
		t.Errorf("report has no par2 repair run: %+v", rep.ToolRuns)
	}
	lintMetrics(t, n)
}

func TestEncryptedJobFails(t *testing.T) {
	work := t.TempDir()
	src := filepath.Join(work, "src")
	rarRelease(t, src, 3<<20, "1m", 10, "-hpsecret")
	pv := startProvider(t, work, src)
	n := startNode(t, work, pv, 8)

	id := n.addFile("Encrypted.Movie.2026", release(t, src, served(t, src), nil))
	slot := n.waitHistory(id, time.Minute, "Completed", "Failed")
	if slot.Status != "Failed" || slot.FailMessage != "Unpacking failed, archive requires a password" {
		t.Fatalf("job %s: %+v", id, slot)
	}
	n.requireTree()
}

func TestUnrepairableFailsBeforeDownloadEnds(t *testing.T) {
	work := t.TempDir()
	src := filepath.Join(work, "src")
	rarRelease(t, src, 96<<20, "4m", 5)
	pv := startProvider(t, work, src)
	n := startNode(t, work, pv, 8)

	// All of the first 4 MiB volume is gone: 4% of the data against 5%
	// recovery is fine, so lose the second volume too.
	lost := func(name string, _ int) bool { return name == "release.part01.rar" || name == "release.part02.rar" }
	nzb := release(t, src, served(t, src), lost)
	total := strings.Count(string(nzb), "<segment ") - strings.Count(string(nzb), "@e2e<")

	id := n.addFile("Unrepairable.Movie.2026", nzb)
	slot := n.waitHistory(id, time.Minute, "Completed", "Failed")
	if slot.Status != "Failed" {
		t.Fatalf("job %s: %+v", id, slot)
	}
	d := n.diagnostics()
	if d.Providers[0].Served >= int64(total) {
		t.Errorf("served %d of %d articles: the job failed only after the download ended", d.Providers[0].Served, total)
	}
	t.Logf("failed with %q after %d of %d available articles", slot.FailMessage, d.Providers[0].Served, total)
	n.requireTree()
}

func TestDeleteDuringUnpackLeavesNothing(t *testing.T) {
	work := t.TempDir()
	src := filepath.Join(work, "src")
	files := filepath.Join(work, "files")
	if err := os.MkdirAll(filepath.Join(files, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 20000 {
		if err := os.WriteFile(filepath.Join(files, "d", strconv.Itoa(i)+".txt"), random(t, 512), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	sh(t, files, "rar", "a", "-m0", "-idq", "-v4m", filepath.Join(src, "release.rar"), "d")
	pv := startProvider(t, work, src)
	n := startNode(t, work, pv, 8)

	id := n.addFile("Many.Files.2026", release(t, src, served(t, src), nil))
	n.waitHistory(id, time.Minute, "Extracting")
	// Extracting starts with a listing; wait until unrar is writing files.
	for deadline := time.Now().Add(time.Minute); staged(n) < 100; {
		if time.Now().After(deadline) {
			t.Fatalf("unrar wrote no files under staging/ within a minute: %+v", n.history())
		}
		time.Sleep(2 * time.Millisecond)
	}
	n.sab(url.Values{"mode": {"history"}, "name": {"delete"}, "value": {id}, "del_files": {"1"}}, nil)
	n.requireTree()
	for _, s := range n.history() {
		if s.NzoID == id {
			t.Errorf("deleted job still in the history: %+v", s)
		}
	}
	// A killed unrar must not leave files behind after the delete returns.
	time.Sleep(time.Second)
	n.requireTree()
}

func staged(n *node) int {
	c := 0
	for _, e := range n.tree() {
		if strings.HasPrefix(e, "staging/") {
			c++
		}
	}
	return c
}

func TestSIGTERMMidDownloadResumes(t *testing.T) {
	work := t.TempDir()
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	big := random(t, 512<<20)
	if err := os.WriteFile(filepath.Join(src, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(big)
	pv := startProvider(t, work, src)
	n := startNode(t, work, pv, 20)

	nzb := release(t, src, []string{"big.bin"}, nil)
	total := strings.Count(string(nzb), "<segment ")
	id := n.addFile("Big.Download.2026", nzb)
	d := waitServed(t, n, id, int64(total)*15/100)
	fetch := 0
	for _, c := range d.Providers[0].Conns {
		if c.Lane == "fetch" {
			fetch++
		}
	}
	if d.Providers[0].Connections != 20 || fetch == 0 {
		t.Errorf("diagnostics mid-download show no fetch connections: %+v", d.Providers)
	}

	n.stop(syscall.SIGTERM)
	t.Logf("SIGTERM after %d of %d articles", d.Providers[0].Served, total)
	n.start()
	if q := n.queue(); len(q) != 1 || q[0].Percentage == "0" {
		t.Errorf("queue after restart lost the progress: %+v", q)
	}
	slot := n.waitHistory(id, 2*time.Minute, "Completed", "Failed")
	if slot.Status != "Completed" {
		t.Fatalf("job %s: %+v", id, slot)
	}
	again := n.diagnostics().Providers[0].Served
	if again >= int64(total)*95/100 {
		t.Errorf("after restart fetched %d of %d articles: the download did not resume", again, total)
	}
	t.Logf("after restart fetched %d of %d articles", again, total)
	f, err := os.Open(filepath.Join(slot.Storage, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Sum(nil); !bytes.Equal(got, want[:]) {
		t.Fatal("resumed big.bin differs from the source")
	}
	n.requireTree("complete/default", "complete/default/Big.Download.2026", "complete/default/Big.Download.2026/big.bin")
	lintMetrics(t, n)
}

// waitServed polls the diagnostics until the provider has served at least
// n articles, which it counts live, and returns them.
func waitServed(t *testing.T, n *node, id string, want int64) diagnostics {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if d := n.diagnostics(); d.Providers[0].Served >= want {
			return d
		}
		for _, s := range n.history() {
			if s.NzoID == id {
				t.Fatalf("job %s left the queue before %d articles: %+v", id, want, s)
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("job %s: %d articles not served after a minute", id, want)
	return diagnostics{}
}

type diagnostics struct {
	Providers []struct {
		Connections int   `json:"connections"`
		Served      int64 `json:"served"`
		Conns       []struct {
			Lane  string `json:"lane"`
			State string `json:"state"`
		} `json:"conns"`
	} `json:"providers"`
}

func (n *node) diagnostics() diagnostics {
	n.t.Helper()
	var d diagnostics
	n.native(http.MethodGet, "/api/v1/diagnostics", nil, &d)
	if len(d.Providers) != 1 {
		b, _ := json.Marshal(d)
		n.t.Fatalf("diagnostics: want one provider: %s", b)
	}
	return d
}

// lintMetrics runs on the live scrape the checks `promtool check metrics`
// runs: promtool calls this same promlint package.
func lintMetrics(t *testing.T, n *node) {
	t.Helper()
	body := get(t, n.base+"/metrics")
	problems, err := promlint.New(bytes.NewReader(body)).Lint()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("promlint: %s: %s", p.Metric, p.Text)
	}
	for _, want := range []string{"snzbd_articles_total", "snzbd_sabnzbd_requests_total", "process_resident_memory_bytes"} {
		if !bytes.Contains(body, []byte("\n"+want)) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
}
