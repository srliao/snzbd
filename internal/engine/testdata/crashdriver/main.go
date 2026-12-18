// Command crashdriver proves startup reconcile on the real engine with real
// par2 and unrar over enginetest.Pool. It builds a RAR+par2 release with one
// corrupt article, measures one clean run, then for each trial starts a
// child process on a fresh state, kills it with SIGKILL at a random point of
// that run, and starts it again. Each restart must converge to completed
// with one published copy identical to the source and nothing left in
// incomplete/ or staging/.
//
//	PATH=$PWD/.tools:$PATH go run ./internal/engine/testdata/crashdriver -work DIR [-trials 20]
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
	"github.com/srliao/snzbd/internal/tools"
)

const (
	segSize   = 256 << 10
	fetchCost = 80 * time.Millisecond
	name      = "Movie.2026.1080p"
)

func main() {
	work := flag.String("work", "", "empty folder for the fixture and the trials")
	trials := flag.Int("trials", 20, "kill and restart this many times")
	child := flag.String("child", "", "run the engine on this trial folder until the job is final")
	flag.Parse()
	var err error
	switch {
	case *child != "":
		err = runChild(*work, *child)
	case *work == "":
		err = errors.New("-work is required")
	default:
		err = runParent(*work, *trials)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "crashdriver:", err)
		os.Exit(1)
	}
}

func runParent(work string, trials int) error {
	src := filepath.Join(work, "src")
	if err := fixture(src); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	start := time.Now()
	if err := child(self, work, filepath.Join(work, "clean"), 0).Wait(); err != nil {
		return fmt.Errorf("clean run: %w", err)
	}
	total := time.Since(start)
	if err := check(filepath.Join(work, "clean"), src); err != nil {
		return fmt.Errorf("clean run: %w", err)
	}
	fmt.Printf("clean run: completed in %s\n", total.Round(time.Millisecond))

	for i := 1; i <= trials; i++ {
		dir := filepath.Join(work, fmt.Sprintf("trial%02d", i))
		at := time.Duration(mrand.Int64N(int64(total)))
		cmd := child(self, work, dir, i)
		time.Sleep(at)
		_ = cmd.Process.Signal(syscall.SIGKILL)
		_ = cmd.Wait()
		found, err := crashState(dir)
		if err != nil {
			return fmt.Errorf("trial %d: %w", i, err)
		}
		restart := time.Now()
		if err := child(self, work, dir, i).Wait(); err != nil {
			return fmt.Errorf("trial %d restart: %w", i, err)
		}
		if err := check(dir, src); err != nil {
			return fmt.Errorf("trial %d: %w", i, err)
		}
		fmt.Printf("trial %02d: SIGKILL at %6s, left %s; restart completed in %s, no strays, output identical\n",
			i, at.Round(time.Millisecond), found, time.Since(restart).Round(time.Millisecond))
	}
	fmt.Printf("\nall %d trials converged to completed\n", trials)
	return nil
}

func child(self, work, dir string, trial int) *exec.Cmd {
	cmd := exec.Command(self, "-work", work, "-child", dir)
	log, err := os.OpenFile(filepath.Join(work, fmt.Sprintf("trial%02d.log", trial)), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err == nil {
		cmd.Stdout, cmd.Stderr = log, log
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "crashdriver: start child:", err)
		os.Exit(1)
	}
	return cmd
}

// crashState names the job's stored state and what the kill left in the
// work folders.
func crashState(dir string) (string, error) {
	state := "no job"
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err == nil {
		st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"))
		if err != nil {
			return "", err
		}
		jobs, err := st.Jobs(context.Background())
		_ = st.Close()
		if err != nil {
			return "", err
		}
		if len(jobs) > 0 {
			state = string(jobs[0].State)
		}
	}
	inc, _ := os.ReadDir(filepath.Join(dir, "incomplete"))
	stg, _ := os.ReadDir(filepath.Join(dir, "staging"))
	return fmt.Sprintf("%-11s incomplete/ %d staging/ %d", state, len(inc), len(stg)), nil
}

// check asserts the end state of a trial: one completed job, one published
// folder whose movie.mkv equals the source, and empty work folders.
func check(dir, src string) error {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "state.db"))
	if err != nil {
		return err
	}
	jobs, err := st.Jobs(ctx)
	_ = st.Close()
	if err != nil {
		return err
	}
	if len(jobs) != 1 || jobs[0].State != job.Completed {
		return fmt.Errorf("jobs = %+v, want one completed", jobs)
	}
	for _, root := range []string{"incomplete", "staging"} {
		entries, err := os.ReadDir(filepath.Join(dir, root))
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			return fmt.Errorf("%s/ holds %d strays, first %s", root, len(entries), entries[0].Name())
		}
	}
	out, err := os.ReadDir(filepath.Join(dir, "complete", "movies"))
	if err != nil {
		return err
	}
	if len(out) != 1 || filepath.Join(dir, "complete", "movies", out[0].Name()) != jobs[0].OutputPath {
		return fmt.Errorf("complete/movies holds %d entries, want only %s", len(out), jobs[0].OutputPath)
	}
	got, err := os.ReadFile(filepath.Join(jobs[0].OutputPath, "movie.mkv"))
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(src, "movie.mkv"))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("published movie.mkv differs from the source")
	}
	return nil
}

// runChild runs the engine on dir, adds the release (a duplicate add after
// a restart returns the stored job), and returns once the job is final.
func runChild(work, dir string) error {
	syscall.Umask(0o002)
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return err
	}
	files, err := posted(filepath.Join(work, "src"))
	if err != nil {
		return err
	}
	pool := &slowPool{Pool: enginetest.NewPool(4)}
	nzb := pool.Post(segSize, files...)
	pool.Corrupt("release.part2.rar", 1)

	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "state.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	set := settings.Default()
	set.APIKey = "crash"
	set.Categories = append(set.Categories, settings.Category{Name: "movies", Folder: "movies"})
	if err := st.SaveSettings(ctx, set); err != nil {
		return err
	}
	folders := engine.Folders{
		Incomplete: filepath.Join(dir, "incomplete"),
		Staging:    filepath.Join(dir, "staging"),
		Complete:   filepath.Join(dir, "complete"),
	}
	if err := os.MkdirAll(folders.Complete, 0o775); err != nil {
		return err
	}
	eng, err := engine.New(st, pool, tools.New(log), folders, metrics.New(prometheus.NewRegistry()), log)
	if err != nil {
		return err
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.Run(runCtx) }()
	id, _, err := eng.Add(ctx, nzb, engine.AddInput{Name: name, Category: "movies", Source: job.SourceArr})
	if err == nil {
		err = waitFinal(ctx, eng, id)
	}
	stop()
	if rerr := <-done; err == nil {
		err = rerr
	}
	return err
}

func waitFinal(ctx context.Context, eng *engine.Engine, id job.ID) error {
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		views, err := eng.Jobs(ctx, engine.Filter{Final: true})
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(views, func(v engine.JobView) bool { return v.ID == id }); i >= 0 {
			if views[i].State != job.Completed {
				return fmt.Errorf("job %s ended %s: %s", id, views[i].State, views[i].Reason)
			}
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("job %s not final after 3 minutes", id)
}

// slowPool spends fetchCost on each article, so the download lasts long
// enough for a kill to land in it.
type slowPool struct{ *enginetest.Pool }

func (p *slowPool) Fetch(ctx context.Context, a article.Article, w io.WriterAt) (article.Result, error) {
	select {
	case <-ctx.Done():
		return article.Result{}, ctx.Err()
	case <-time.After(fetchCost):
	}
	return p.Pool.Fetch(ctx, a, w)
}

// fixture writes a 24 MiB random movie.mkv and packs it as RAR volumes of
// 6 MiB with 10% par2 recovery.
func fixture(dir string) error {
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return err
	}
	movie := make([]byte, 24<<20)
	_, _ = rand.Read(movie)
	if err := os.WriteFile(filepath.Join(dir, "movie.mkv"), movie, 0o664); err != nil {
		return err
	}
	for _, s := range [][]string{
		{"rar", "a", "-m0", "-v6m", "-idq", "release.rar", "movie.mkv"},
		{"sh", "-c", "par2 create -q -r10 release.par2 release.part*.rar"},
	} {
		cmd := exec.Command(s[0], s[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w\n%s", strings.Join(s, " "), err, out)
		}
	}
	return nil
}

// posted reads the release files in name order, so every child posts the
// same Message-IDs and its NZB has the same key.
func posted(dir string) ([]enginetest.File, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []enginetest.File
	for _, e := range entries {
		if e.Name() == "movie.mkv" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		files = append(files, enginetest.File{Name: e.Name(), Data: b})
	}
	return files, nil
}
