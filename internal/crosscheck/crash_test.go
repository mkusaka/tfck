package crosscheck

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// crashKnown skips a bug that is open: its oracle, its site, and its shape.
var crashKnown []struct {
	oracle, site string
	shape        func(c crashCase, detail string) bool
}

func crashOpen(f crashFail, c crashCase) bool {
	for _, k := range crashKnown {
		if f.Oracle == k.oracle && f.Site == k.site && (k.shape == nil || k.shape(c, f.Detail)) {
			return true
		}
	}
	return false
}

const (
	crashMark      = "crash-result "
	crashTimeLimit = 30 * time.Second
)

// TestCrashChild runs the cases that it reads. A panic in another goroutine, a
// stack overflow or a hang ends a process, so the inputs run in one of their own.
func TestCrashChild(t *testing.T) {
	if os.Getenv("TFCK_CRASH_CHILD") == "" {
		t.Skip("runs below TestCrash")
	}
	dir := t.TempDir()
	in := json.NewDecoder(os.Stdin)
	for {
		var c crashCase
		if in.Decode(&c) != nil {
			return
		}
		b, _ := json.Marshal(crashExecute(crashDecode(c), dir))
		fmt.Printf("\n%s%s\n", crashMark, b)
	}
}

type crashChild struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    chan string
	stderr *bytes.Buffer
	home   string
}

func (c *crashChild) stop() {
	if c.cmd != nil {
		_ = c.in.Close()
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
		c.cmd = nil
	}
}

func (c *crashChild) start(t *testing.T) {
	c.cmd = exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.timeout=0")
	// Nothing of the caller's environment reaches the analysis.
	c.cmd.Env = []string{"TFCK_CRASH_CHILD=1", "HOME=" + c.home, "TMPDIR=" + c.home, "XDG_CACHE_HOME=" + c.home, "PATH=", "GOMAXPROCS=1", "GORACE=atexit_sleep_ms=0"}
	c.in, _ = c.cmd.StdinPipe()
	pipe, _ := c.cmd.StdoutPipe()
	c.stderr = &bytes.Buffer{}
	c.cmd.Stderr = c.stderr
	if err := c.cmd.Start(); err != nil {
		t.Error(err)
		return
	}
	out := make(chan string, 1)
	c.out = out
	go func() {
		defer close(out)
		r := bufio.NewReader(pipe)
		for {
			line, err := r.ReadString('\n')
			if result, ok := strings.CutPrefix(line, crashMark); ok {
				out <- result
			}
			if err != nil {
				return
			}
		}
	}()
}

func (c *crashChild) run(t *testing.T, in crashCase) []crashFail {
	if c.cmd == nil {
		c.start(t)
	}
	b, err := json.Marshal(crashEncode(in))
	if err != nil {
		t.Error(err)
		return nil
	}
	_, _ = c.in.Write(append(b, '\n'))
	select {
	case line, ok := <-c.out:
		var out []crashFail
		if ok && json.Unmarshal([]byte(line), &out) == nil {
			return out
		}
		_ = c.cmd.Wait()
		text := c.stderr.String()
		c.cmd = nil
		for _, mark := range []string{"panic:", "fatal error:"} {
			if at := strings.Index(text, mark); at >= 0 {
				text = text[at:]
				break
			}
		}
		return []crashFail{{"crash", in.Only, crashSite(text), fmt.Sprintf("%.3000s", text)}}
	case <-time.After(crashTimeLimit):
		c.stop()
		return []crashFail{{"hang", in.Only, "time limit", fmt.Sprint("no answer in ", crashTimeLimit)}}
	}
}

// JSON cannot carry invalid UTF-8, so files travel quoted.
func crashEncode(c crashCase) crashCase {
	quote := func(m map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			out[k] = strconv.QuoteToASCII(v)
		}
		return out
	}
	c.Files, c.Base = quote(c.Files), quote(c.Base)
	return c
}

func crashDecode(c crashCase) crashCase {
	for _, m := range []map[string]string{c.Files, c.Base} {
		for k, v := range m {
			m[k], _ = strconv.Unquote(v)
		}
	}
	return c
}

// crashShow prints a case: its files, and those of the base that differ.
func crashShow(c crashCase) string {
	var out strings.Builder
	show := func(prefix, name, text string) {
		if len(text) > 2000 {
			text = text[:2000] + "..."
		}
		fmt.Fprintf(&out, "--- %s%s\n%s\n", prefix, name, strconv.Quote(text))
	}
	for _, name := range slices.Sorted(maps.Keys(c.Files)) {
		show("", name, c.Files[name])
	}
	if !maps.Equal(c.Files, c.Base) {
		for _, name := range slices.Sorted(maps.Keys(c.Base)) {
			show("base/", name, c.Base[name])
		}
	}
	return out.String()
}

// TestCrash breaks configurations in many ways and gives them to everything a
// user can reach. TFCK_CROSSCHECK=N multiplies the number of inputs,
// TFCK_CRASH_FOR runs for a duration, TFCK_CROSSCHECK_SEED starts elsewhere.
func TestCrash(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("TFCK_CROSSCHECK"))
	count, shrinks := uint64(48*max(1, n)), 200
	if n > 1 {
		shrinks = 1500
	}
	first := firstSeed(t)
	var deadline time.Time
	if d, err := time.ParseDuration(os.Getenv("TFCK_CRASH_FOR")); err == nil {
		deadline, count = time.Now().Add(d), 1<<40
	}
	corpus := crashCorpus()
	var mu sync.Mutex
	found := map[string]bool{}
	next := first
	home := t.TempDir()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			child := &crashChild{home: home}
			defer child.stop()
			for {
				mu.Lock()
				seed := next
				done := seed >= first+count || !deadline.IsZero() && time.Now().After(deadline)
				if !done {
					next++
				}
				mu.Unlock()
				if done {
					return
				}
				in := crashInput(seed, corpus)
				start := time.Now()
				fails := child.run(t, in)
				if took := time.Since(start); took > 5*time.Second {
					t.Logf("seed %d took %v", seed, took.Round(time.Second))
				}
				for _, f := range fails {
					mu.Lock()
					old := found[f.key()]
					found[f.key()] = true
					mu.Unlock()
					if old || crashOpen(f, in) {
						continue
					}
					report := crashReport(child, t, in, f, shrinks)
					mu.Lock()
					t.Error(report)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	t.Logf("%d inputs, failures: %q", next-first, slices.Sorted(maps.Keys(found)))
}

// crashReport finds the entry point of a failure and the least input with it.
func crashReport(child *crashChild, t *testing.T, in crashCase, f crashFail, shrinks int) string {
	same := func(c crashCase) (crashFail, bool) {
		for _, g := range child.run(t, c) {
			if g.Oracle == f.Oracle && g.Site == f.Site && (g.Entry == f.Entry || f.Entry == "") {
				return g, true
			}
		}
		return crashFail{}, false
	}
	entries := []string{f.Entry}
	if f.Entry == "" { // The process died: run one entry point at a time.
		entries = []string{"load", "analyze", "repository", "fix", "lsp", "workspace", "edit"}
	}
	shrunk := "not reproduced alone"
	for _, entry := range entries {
		only := in
		only.Only = entry
		if g, ok := same(only); ok {
			f.Entry, f.Detail = entry, g.Detail
			in = crashShrink(only, shrinks, func(c crashCase) bool { _, ok := same(c); return ok })
			shrunk = "shrunk"
			if g, ok := same(in); ok {
				f.Detail = g.Detail
			}
			break
		}
	}
	return fmt.Sprintf("seed %d: %s (%s)\n%s\n%s", in.Seed, f.key(), shrunk, f.Detail, crashShow(in))
}

func FuzzCrossCrashSeed(f *testing.F) {
	for seed := range uint64(4) {
		f.Add(seed)
	}
	corpus := crashCorpus()
	f.Fuzz(func(t *testing.T, seed uint64) { crashFuzz(t, crashInput(seed, corpus)) })
}

func FuzzCrossCrashFiles(f *testing.F) {
	for seed := range uint64(4) {
		files := crashInput(seed, nil).Files
		f.Add(files["main.tf"], files["schema.json"], "v0 = 1\n")
	}
	f.Fuzz(func(t *testing.T, config, schema, vars string) {
		files := map[string]string{"main.tf": config, "schema.json": schema, "terraform.tfvars": vars}
		crashFuzz(t, crashCase{Files: files, Base: maps.Clone(files)})
	})
}

func crashFuzz(t *testing.T, c crashCase) {
	for _, f := range crashExecute(c, t.TempDir()) {
		if !crashOpen(f, c) {
			t.Errorf("%s\n%s\n%s", f.key(), f.Detail, crashShow(c))
		}
	}
}
