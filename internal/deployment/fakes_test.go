package deployment

import (
	"context"
	"errors"
	"sync"
	"time"
)

// fakes implements all collaborator ports with a call recorder, injectable
// errors per call name and optional blocking hooks.
type fakes struct {
	mu    sync.Mutex
	calls []string
	errs  map[string]error
	hooks map[string]func(ctx context.Context) error
	man   *Manifest
	regs  []string // host=addr of Register calls
	ids   []string // reported by ListDeploymentIDs
}

func (f *fakes) ListDeploymentIDs(ctx context.Context) ([]string, error) {
	if err := f.record(ctx, "list"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ids...), nil
}

func (f *fakes) setIDs(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = ids
}

func newFakes() *fakes {
	return &fakes{
		errs:  map[string]error{},
		hooks: map[string]func(context.Context) error{},
		man:   &Manifest{InitCommand: "seed"},
	}
}

func (f *fakes) setErr(name string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[name] = err
}

func (f *fakes) setHook(name string, h func(context.Context) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hooks[name] = h
}

func (f *fakes) record(ctx context.Context, name string) error {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	err, hook := f.errs[name], f.hooks[name]
	f.mu.Unlock()
	if hook != nil {
		if herr := hook(ctx); herr != nil {
			return herr
		}
	}
	return err
}

func (f *fakes) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakes) count(name string) int {
	n := 0
	for _, c := range f.callList() {
		if c == name {
			n++
		}
	}
	return n
}

func (f *fakes) Fetch(ctx context.Context, _ Source, _ string) error { return f.record(ctx, "fetch") }
func (f *fakes) Read(string) (*Manifest, error) {
	if err := f.record(context.Background(), "manifest"); err != nil {
		return nil, err
	}
	return f.man, nil
}
func (f *fakes) Allocate(ctx context.Context, id string) (string, error) {
	if err := f.record(ctx, "allocate"); err != nil {
		return "", err
	}
	return id + ".qa.example.com", nil
}
func (f *fakes) Build(ctx context.Context, _, _ string, _ *Manifest) (Image, error) {
	return Image{Ref: "img"}, f.record(ctx, "build")
}
func (f *fakes) Start(ctx context.Context, _ string, _ Image, _ *Manifest, _ string) (Handle, error) {
	return Handle{Addr: "x:1"}, f.record(ctx, "start")
}
func (f *fakes) Register(ctx context.Context, host string, h Handle) error {
	f.mu.Lock()
	f.regs = append(f.regs, host+"="+h.Addr)
	f.mu.Unlock()
	return f.record(ctx, "register")
}
func (f *fakes) Init(ctx context.Context, _ string, _ *Manifest, _ Handle) error {
	return f.record(ctx, "init")
}
func (f *fakes) Release(ctx context.Context, _ string) error { return f.record(ctx, "release") }
func (f *fakes) Stop(ctx context.Context, _ string) error    { return f.record(ctx, "stop") }

// fakeClock is a settable clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// failingStore fails Update for one id once armed.
type failingStore struct {
	Store
	mu     sync.Mutex
	failID string
}

func (s *failingStore) Update(ctx context.Context, d *Deployment) error {
	s.mu.Lock()
	fail := s.failID == d.ID
	s.mu.Unlock()
	if fail {
		return errors.New("store down")
	}
	return s.Store.Update(ctx, d)
}
