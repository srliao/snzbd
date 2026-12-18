//go:build e2e

// Package e2e runs the built snzbd binary against cmd/fakenntp and the real
// par2, unrar and rar, and drives it through the SABnzbd API the way Sonarr
// and Radarr do.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.uber.org/goleak"
)

const apiKey = "e2e-key"

var bin struct{ snzbd, fakenntp string }

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "snzbd-e2e-bin")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	bin.snzbd, bin.fakenntp = filepath.Join(dir, "snzbd"), filepath.Join(dir, "fakenntp")
	for _, b := range [][]string{
		{"build", "-tags", "e2e", "-o", bin.snzbd, "../cmd/snzbd"},
		{"build", "-o", bin.fakenntp, "../cmd/fakenntp"},
	} {
		cmd := exec.CommandContext(context.Background(), "go", b...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "e2e: go", strings.Join(b, " "), err)
			return 1
		}
	}
	for _, tool := range []string{"par2", "unrar", "rar", "7zz"} {
		if _, err := exec.LookPath(tool); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: %s not on PATH; run just tools\n", tool)
			return 1
		}
	}
	code := m.Run()
	if code == 0 {
		if err := goleak.Find(); err != nil {
			fmt.Fprintln(os.Stderr, "e2e:", err)
			code = 1
		}
	}
	return code
}

// proc is a child process whose stderr is copied to a file and scanned
// for one line.
type proc struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

// start runs name and returns once a stderr line matches want, with the
// first submatch.
func start(t *testing.T, logPath string, env []string, want *regexp.Regexp, name string, args ...string) (*proc, string) {
	t.Helper()
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Env = append(os.Environ(), env...)
	pr, pw := io.Pipe()
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{cmd: cmd, done: make(chan struct{})}
	found := make(chan string, 1)
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			_, _ = fmt.Fprintln(logf, line)
			if m := want.FindStringSubmatch(line); m != nil {
				select {
				case found <- m[1]:
				default:
				}
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	go func() {
		p.err = cmd.Wait()
		_ = pw.Close()
		<-copied
		_ = logf.Close()
		close(p.done)
	}()
	t.Cleanup(func() { p.stop(t, syscall.SIGKILL) })
	select {
	case v := <-found:
		return p, v
	case <-p.done:
		t.Fatalf("%s exited before it was ready: %v (log %s)", filepath.Base(name), p.err, logPath)
	case <-time.After(30 * time.Second):
		t.Fatalf("%s not ready after 30s (log %s)", filepath.Base(name), logPath)
	}
	return nil, ""
}

// stop signals the process and waits for it to exit.
func (p *proc) stop(t *testing.T, sig syscall.Signal) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(sig)
	select {
	case <-p.done:
	case <-time.After(60 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
		t.Errorf("%s ignored %v for 60s", filepath.Base(p.cmd.Path), sig)
	}
}

// usage is the exited process's peak RSS in bytes and CPU time.
func (p *proc) usage() (maxRSS int64, cpu time.Duration) {
	ru := p.cmd.ProcessState.SysUsage().(*syscall.Rusage)
	maxRSS = ru.Maxrss
	if runtime.GOOS != "darwin" {
		maxRSS *= 1024 // Linux reports KiB
	}
	return maxRSS, p.cmd.ProcessState.UserTime() + p.cmd.ProcessState.SystemTime()
}

// provider is a running fakenntp serving every file in its directory.
type provider struct {
	host string
	port int
	ca   string
	proc *proc
}

var servingLine = regexp.MustCompile(`serving \d+ files from .* on (\S+)$`)

func startProvider(t *testing.T, work, src string, args ...string) provider {
	t.Helper()
	ca := filepath.Join(work, "ca.pem")
	args = append([]string{"-dir", src, "-ca", ca, "-part", "131072"}, args...)
	p, addr := start(t, filepath.Join(work, "fakenntp.log"), nil, servingLine, bin.fakenntp, args...)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(port)
	return provider{host: host, port: n, ca: ca, proc: p}
}

// node is one snzbd process with its own folders.
type node struct {
	t    *testing.T
	work string
	env  []string
	base string
	proc *proc
}

var listeningLine = regexp.MustCompile(`msg=listening addr=(\S+)`)

// startNode starts snzbd, saves pv as its only provider with conns
// connections, and restarts it, because a provider change applies at the
// next start.
func startNode(t *testing.T, work string, pv provider, conns int, extraEnv ...string) *node {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(work, "complete"), 0o775); err != nil {
		t.Fatal(err)
	}
	n := &node{t: t, work: work, env: append([]string{
		"SNZBD_LISTEN=127.0.0.1:0",
		"SNZBD_SEED_API_KEY=" + apiKey,
		"SNZBD_CONFIG_DIR=" + work,
		"SNZBD_INCOMPLETE_DIR=" + filepath.Join(work, "incomplete"),
		"SNZBD_STAGING_DIR=" + filepath.Join(work, "staging"),
		"SNZBD_COMPLETE_DIR=" + filepath.Join(work, "complete"),
		"SNZBD_E2E_ROOT_CA=" + pv.ca,
	}, extraEnv...)}
	n.start()
	var set map[string]any
	n.native(http.MethodGet, "/api/v1/settings", nil, &set)
	set["providers"] = []map[string]any{{
		"host": pv.host, "port": pv.port, "user": "", "password": "",
		"connections": conns, "group": 0, "pipeline_depth": 4,
	}}
	n.native(http.MethodPut, "/api/v1/settings", set, nil)
	n.stop(syscall.SIGTERM)
	n.start()
	return n
}

func (n *node) start() {
	n.t.Helper()
	p, addr := start(n.t, filepath.Join(n.work, "snzbd.log"), n.env, listeningLine, bin.snzbd)
	n.proc, n.base = p, "http://"+addr
	deadline := time.Now().Add(30 * time.Second)
	for {
		var resp *http.Response
		req, err := http.NewRequestWithContext(n.t.Context(), http.MethodGet, n.base+"/readyz", nil)
		if err == nil {
			resp, err = http.DefaultClient.Do(req)
		}
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			n.t.Fatalf("snzbd not ready after 30s: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stop signals snzbd and requires a clean exit.
func (n *node) stop(sig syscall.Signal) {
	n.t.Helper()
	n.proc.stop(n.t, sig)
	if n.proc.err != nil {
		n.t.Fatalf("snzbd exited with %v after %v; log %s", n.proc.err, sig, filepath.Join(n.work, "snzbd.log"))
	}
}

func (n *node) native(method, path string, body, out any) {
	n.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			n.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(n.t.Context(), method, n.base+path, r)
	if err != nil {
		n.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	n.do(req, out)
}

func (n *node) do(req *http.Request, out any) {
	n.t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		n.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		n.t.Fatal(err)
	}
	if resp.StatusCode/100 != 2 {
		n.t.Fatalf("%s %s: %d %s", req.Method, req.URL.Path, resp.StatusCode, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			n.t.Fatalf("%s %s: %v: %s", req.Method, req.URL.Path, err, b)
		}
	}
}

// sab makes one SABnzbd API call with the API key.
func (n *node) sab(params url.Values, out any) {
	n.t.Helper()
	params.Set("apikey", apiKey)
	params.Set("output", "json")
	req, err := http.NewRequestWithContext(n.t.Context(), http.MethodGet, n.base+"/api?"+params.Encode(), nil)
	if err != nil {
		n.t.Fatal(err)
	}
	n.do(req, out)
}

// addFile uploads an NZB the way Sonarr does and returns its nzo_id.
func (n *node) addFile(name string, nzb []byte) string {
	n.t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range map[string]string{"mode": "addfile", "apikey": apiKey, "output": "json", "cat": "default"} {
		_ = w.WriteField(k, v)
	}
	fw, err := w.CreateFormFile("name", name+".nzb")
	if err != nil {
		n.t.Fatal(err)
	}
	_, _ = fw.Write(nzb)
	_ = w.Close()
	req, err := http.NewRequestWithContext(n.t.Context(), http.MethodPost, n.base+"/api", &body)
	if err != nil {
		n.t.Fatal(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	var reply struct {
		Status bool     `json:"status"`
		NzoIDs []string `json:"nzo_ids"`
	}
	n.do(req, &reply)
	if !reply.Status || len(reply.NzoIDs) != 1 {
		n.t.Fatalf("addfile %s: %+v", name, reply)
	}
	return reply.NzoIDs[0]
}

type queueSlot struct {
	NzoID      string `json:"nzo_id"`
	Status     string `json:"status"`
	Percentage string `json:"percentage"`
}

type historySlot struct {
	NzoID       string `json:"nzo_id"`
	Status      string `json:"status"`
	FailMessage string `json:"fail_message"`
	Storage     string `json:"storage"`
	Name        string `json:"name"`
}

func (n *node) queue() []queueSlot {
	n.t.Helper()
	var r struct {
		Queue struct {
			Slots []queueSlot `json:"slots"`
		} `json:"queue"`
	}
	n.sab(url.Values{"mode": {"queue"}}, &r)
	return r.Queue.Slots
}

func (n *node) history() []historySlot {
	n.t.Helper()
	var r struct {
		History struct {
			Slots []historySlot `json:"slots"`
		} `json:"history"`
	}
	n.sab(url.Values{"mode": {"history"}}, &r)
	return r.History.Slots
}

// waitHistory polls the history until id shows one of the statuses.
func (n *node) waitHistory(id string, timeout time.Duration, statuses ...string) historySlot {
	n.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, s := range n.history() {
			if s.NzoID == id && slices.Contains(statuses, s.Status) {
				return s
			}
		}
		if time.Now().After(deadline) {
			n.t.Fatalf("job %s not %v after %v; queue %+v history %+v", id, statuses, timeout, n.queue(), n.history())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tree lists every entry under incomplete/, staging/ and complete/,
// relative to the work folder.
func (n *node) tree() []string {
	n.t.Helper()
	var out []string
	for _, root := range []string{"incomplete", "staging", "complete"} {
		err := filepath.WalkDir(filepath.Join(n.work, root), func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(n.work, path)
			if rel != root {
				out = append(out, rel)
			}
			return nil
		})
		if err != nil {
			n.t.Fatal(err)
		}
	}
	return out
}

func (n *node) requireTree(want ...string) {
	n.t.Helper()
	got := n.tree()
	if !slices.Equal(got, want) {
		n.t.Errorf("find incomplete staging complete:\n got %q\nwant %q", got, want)
	}
}

func get(t *testing.T, url string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// NZB files as fakenntp writes them, one per served file.
type nzbSegment struct {
	Bytes  int    `xml:"bytes,attr"`
	Number int    `xml:"number,attr"`
	ID     string `xml:",chardata"`
}

type nzbFile struct {
	Poster   string       `xml:"poster,attr"`
	Date     int64        `xml:"date,attr"`
	Subject  string       `xml:"subject,attr"`
	Groups   []string     `xml:"groups>group"`
	Segments []nzbSegment `xml:"segments>segment"`
}

type nzbDoc struct {
	XMLName xml.Name  `xml:"http://www.newzbin.com/DTD/2003/nzb nzb"`
	Files   []nzbFile `xml:"file"`
}

// release joins fakenntp's per-file NZBs for names into one NZB. lost
// reports the segments (0-based) to replace with message-ids no server
// has.
func release(t *testing.T, src string, names []string, lost func(name string, seg int) bool) []byte {
	t.Helper()
	var doc nzbDoc
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(src, name+".nzb"))
		if err != nil {
			t.Fatal(err)
		}
		var one nzbDoc
		if err := xml.Unmarshal(b, &one); err != nil {
			t.Fatal(err)
		}
		for _, f := range one.Files {
			for i := range f.Segments {
				if lost != nil && lost(name, i) {
					f.Segments[i].ID = fmt.Sprintf("lost.%d.%s@e2e", i, name)
				}
			}
			doc.Files = append(doc.Files, f)
		}
	}
	out, err := xml.MarshalIndent(doc, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte(xml.Header), out...)
}

// sh runs a fixture tool in dir.
func sh(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

// served lists the data files in src that fakenntp serves, sorted.
func served(t *testing.T, src string) []string {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && !strings.HasSuffix(e.Name(), ".nzb") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	return names
}
