// Command livedriver runs the real engine, with real par2 and unrar, over
// enginetest.Pool. It builds a RAR+par2 release, posts it to the fake pool,
// corrupts one article when asked, adds the NZB and waits for the job to
// finish. Then it lists incomplete/, staging/ and complete/ and compares
// the published file with the source.
//
//	PATH=$PWD/.tools:$PATH go run ./internal/engine/testdata/livedriver -work DIR [-corrupt]
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
	"github.com/srliao/snzbd/internal/tools"
)

func main() {
	work := flag.String("work", "", "empty folder for the fixture, the state and the three roots")
	corrupt := flag.Bool("corrupt", false, "corrupt one article of the second RAR volume, so par2 must repair")
	flag.Parse()
	if *work == "" {
		fail(fmt.Errorf("-work is required"))
	}
	if err := run(*work, *corrupt); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "livedriver:", err)
	os.Exit(1)
}

func run(work string, corrupt bool) error {
	syscall.Umask(0o002)
	src := filepath.Join(work, "src")
	movie, files, err := fixture(src)
	if err != nil {
		return err
	}

	pool := enginetest.NewPool(16)
	nzb := pool.Post(256<<10, files...)
	if corrupt {
		pool.Corrupt("release.part2.rar", 1)
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(work, "state.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	set := settings.Default()
	set.APIKey = "live"
	set.Categories = append(set.Categories, settings.Category{Name: "movies", Folder: "movies"})
	if err := st.SaveSettings(ctx, set); err != nil {
		return err
	}
	folders := engine.Folders{
		Incomplete: filepath.Join(work, "incomplete"),
		Staging:    filepath.Join(work, "staging"),
		Complete:   filepath.Join(work, "complete"),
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

	id, _, err := eng.Add(ctx, nzb, engine.AddInput{Name: "Movie.2026.1080p", Category: "movies", Source: job.SourceArr})
	if err != nil {
		stop()
		return err
	}
	view, err := waitFinal(ctx, eng, id)
	stop()
	if rerr := <-done; err == nil {
		err = rerr
	}
	if err != nil {
		return err
	}

	rep, err := eng.Report(ctx, id)
	if err != nil {
		return err
	}
	fmt.Printf("\njob %s: %s reason=%q output=%s\n", id, view.State, view.Reason, view.OutputPath)
	for _, r := range rep.ToolRuns {
		fmt.Printf("tool run: %s %s exit=%d %s\n", r.Tool, strings.Join(r.Args, " "), r.ExitCode, r.Duration.Round(time.Millisecond))
	}
	fmt.Printf("stages: %v\n", rep.Stages)
	fmt.Println()
	for _, root := range []string{folders.Incomplete, folders.Staging, folders.Complete} {
		if err := list(work, root); err != nil {
			return err
		}
	}
	got, err := os.ReadFile(filepath.Join(view.OutputPath, "movie.mkv"))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, movie) {
		return fmt.Errorf("published movie.mkv differs from the source")
	}
	fmt.Println("\ncmp published movie.mkv with the source: IDENTICAL")
	return nil
}

// fixture writes a 3 MiB random movie.mkv, packs it as three RAR volumes
// with 10% par2 recovery, and returns the movie and the files to post.
func fixture(dir string) ([]byte, []enginetest.File, error) {
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return nil, nil, err
	}
	movie := make([]byte, 3<<20)
	_, _ = rand.Read(movie)
	if err := os.WriteFile(filepath.Join(dir, "movie.mkv"), movie, 0o664); err != nil {
		return nil, nil, err
	}
	steps := [][]string{
		{"rar", "a", "-m0", "-v1m", "-idq", "release.rar", "movie.mkv"},
		{"par2", "create", "-q", "-r10", "release.par2", "release.part1.rar", "release.part2.rar", "release.part3.rar"},
	}
	for _, s := range steps {
		cmd := exec.Command(s[0], s[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, nil, fmt.Errorf("%s: %w\n%s", strings.Join(s, " "), err, out)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var files []enginetest.File
	for _, e := range entries {
		if e.Name() == "movie.mkv" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, nil, err
		}
		files = append(files, enginetest.File{Name: e.Name(), Data: b})
		fmt.Printf("posting %s (%d bytes)\n", e.Name(), len(b))
	}
	return movie, files, nil
}

func waitFinal(ctx context.Context, eng *engine.Engine, id job.ID) (engine.JobView, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		views, err := eng.Jobs(ctx, engine.Filter{Final: true})
		if err != nil {
			return engine.JobView{}, err
		}
		if i := slices.IndexFunc(views, func(v engine.JobView) bool { return v.ID == id }); i >= 0 {
			return views[i], nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return engine.JobView{}, fmt.Errorf("job %s did not finish in 2 minutes", id)
}

func list(base, root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(base, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Printf("%s %8d %s\n", info.Mode(), info.Size(), rel)
		return nil
	})
}
