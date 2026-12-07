package gitx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// ErrClosed: the Repo has been closed; blobs can no longer be read.
var ErrClosed = errors.New("gitx: repo is closed")

// defaultCatProcs is the maximum number of concurrent `git cat-file --batch` workers per Repo.
func defaultCatProcs() int { return min(4, max(1, runtime.NumCPU())) }

// catFile manages a bounded, lazily started pool of long-lived `git cat-file --batch` processes.
// Sequential callers reuse a single process; concurrent callers grow the pool lazily up to defaultCatProcs().
// If a process dies or protocol sync is broken (ctx cancelled midway), that request returns an error and the next call
// starts a fresh process; Close waits for all workers to terminate so no child processes leak.
type catFile struct {
	r *Repo

	mu       sync.Mutex // protects cond, slots, starting, closed, max
	cond     *sync.Cond
	slots    []*catSlot
	starting int
	closed   bool
	max      int
}

type catSlot struct {
	busy bool
	p    *catProc
}

type catProc struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr *syncBuf
	done   chan struct{}
	once   sync.Once
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.b.Len() > 8192 {
		return len(p), nil
	}
	return s.b.Write(p)
}
func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.b.String())
}

func (p *catProc) kill() {
	p.once.Do(func() {
		_ = p.in.Close()
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
	})
}

// start launches a new git cat-file --batch process (called without c.mu held).
func (c *catFile) start() (*catProc, error) {
	cmd := exec.Command("git", baseArgs([]string{"cat-file", "--batch"})...)
	cmd.Dir = c.r.Root
	cmd.Env = gitEnv()
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &catProc{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 64<<10), stderr: &syncBuf{}, done: make(chan struct{})}
	cmd.Stderr = p.stderr
	c.r.spawns.Add(1)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("gitx: git cat-file --batch: %w", err)
	}
	go func() { _ = cmd.Wait(); close(p.done) }()
	return p, nil
}

// limit assumes c.mu is held.
func (c *catFile) limit() int {
	if c.max > 0 {
		return c.max
	}
	return defaultCatProcs()
}

func (c *catFile) acquire(ctx context.Context) (*catSlot, error) {
	c.mu.Lock()
	if c.cond == nil {
		c.cond = sync.NewCond(&c.mu)
	}
	c.mu.Unlock()

	stop := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		c.cond.Broadcast()
		c.mu.Unlock()
	})
	defer stop()

	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if c.closed {
			return nil, ErrClosed
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Prefer an idle slot that already has a live process (keeps sequential callers at 1 spawn).
		var cold *catSlot
		for _, s := range c.slots {
			if s.busy {
				continue
			}
			if s.p != nil {
				s.busy = true
				return s, nil
			}
			if cold == nil {
				cold = s
			}
		}
		if cold != nil {
			cold.busy = true
			return cold, nil
		}
		if len(c.slots) < c.limit() {
			s := &catSlot{busy: true}
			c.slots = append(c.slots, s)
			return s, nil
		}
		c.cond.Wait()
	}
}

func (c *catFile) release(s *catSlot) {
	c.mu.Lock()
	s.busy = false
	if c.cond != nil {
		c.cond.Signal()
	}
	c.mu.Unlock()
}

func (c *catFile) slotProc(s *catSlot) (*catProc, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if s.p != nil {
		p := s.p
		c.mu.Unlock()
		return p, nil
	}
	c.starting++
	c.mu.Unlock()

	p, err := c.start()

	c.mu.Lock()
	c.starting--
	if c.cond != nil {
		c.cond.Broadcast()
	}
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if c.closed {
		c.mu.Unlock()
		p.kill()
		<-p.done
		return nil, ErrClosed
	}
	s.p = p
	c.mu.Unlock()
	return p, nil
}

func (c *catFile) drop(s *catSlot, p *catProc) {
	p.kill()
	c.mu.Lock()
	if s.p == p {
		s.p = nil
	}
	c.mu.Unlock()
}

func (c *catFile) close() error {
	c.mu.Lock()
	c.closed = true
	if c.cond == nil {
		c.cond = sync.NewCond(&c.mu)
	}
	c.cond.Broadcast()
	for c.starting > 0 {
		c.cond.Wait()
	}
	var procs []*catProc
	for _, s := range c.slots {
		if s.p != nil {
			procs = append(procs, s.p)
			s.p = nil
		}
	}
	c.mu.Unlock()
	for _, p := range procs {
		p.kill()
	}
	for _, p := range procs {
		<-p.done
	}
	return nil
}

// get reads blob content by OID. A missing blob → error wrapping fs.ErrNotExist (the process stays usable).
func (c *catFile) get(ctx context.Context, oid string) ([]byte, error) {
	if oid == "" || strings.ContainsAny(oid, " \t\r\n\x00") {
		return nil, fmt.Errorf("gitx: invalid OID %q", oid)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, err := c.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.release(s)

	p, err := c.slotProc(s)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, p.kill)
	defer stop()

	data, err := c.exchange(p, oid)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		c.drop(s, p)
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return nil, ErrClosed
		}
		if se := p.stderr.String(); se != "" {
			err = fmt.Errorf("%w: %s", err, se)
		}
		return nil, err
	}
	return data, nil
}

func (c *catFile) exchange(p *catProc, oid string) ([]byte, error) {
	if _, err := io.WriteString(p.in, oid+"\n"); err != nil {
		return nil, fmt.Errorf("gitx: cat-file write request: %w", err)
	}
	line, err := p.out.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("gitx: cat-file read header (process died?): %w", err)
	}
	f := strings.Split(strings.TrimRight(line, "\r\n"), " ")
	if len(f) == 2 && f[1] == "missing" {
		return nil, fmt.Errorf("gitx: blob %s: %w", oid, fs.ErrNotExist)
	}
	if len(f) != 3 {
		return nil, fmt.Errorf("gitx: unparseable cat-file header: %q", line)
	}
	if f[1] != "blob" {
		// Header fully read; the body would have to be swallowed to stay in sync — simpler to report failure and let drop() restart.
		return nil, fmt.Errorf("gitx: %s is %s, not a blob", oid, f[1])
	}
	n, err := strconv.Atoi(f[2])
	if err != nil || n < 0 {
		return nil, fmt.Errorf("gitx: invalid cat-file size: %q", line)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(p.out, buf); err != nil {
		return nil, fmt.Errorf("gitx: cat-file read blob body: %w", err)
	}
	if b, err := p.out.ReadByte(); err != nil || b != '\n' {
		return nil, fmt.Errorf("gitx: cat-file missing trailing LF (%v)", err)
	}
	return buf, nil
}
