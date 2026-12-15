package expiry

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"
)

type fakeSource struct {
	list []Deployment
	err  error
}

func (f fakeSource) ListActive(context.Context) ([]Deployment, error) { return f.list, f.err }

type fakeExpirer struct {
	calls []string
	fail  map[string]bool
}

func (f *fakeExpirer) Expire(_ context.Context, id string) error {
	f.calls = append(f.calls, id)
	if f.fail[id] {
		return errors.New("boom")
	}
	return nil
}

var now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func sweeper(src DeploymentSource, ex Expirer) *Sweeper {
	return &Sweeper{Source: src, Expirer: ex, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestSweepExpiresOnlyPastDeadline(t *testing.T) {
	tests := []struct {
		name string
		list []Deployment
		want []string
	}{
		{"past", []Deployment{{"a", "running", now.Add(-time.Minute)}}, []string{"a"}},
		{"future", []Deployment{{"a", "running", now.Add(time.Minute)}}, nil},
		{"mixed starting", []Deployment{
			{"a", "running", now.Add(time.Minute)},
			{"b", "starting", now.Add(-time.Hour)},
			{"c", "running", now.Add(-time.Second)}}, []string{"b", "c"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ex := &fakeExpirer{}
			res, err := sweeper(fakeSource{list: tc.list}, ex).Sweep(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ex.calls, tc.want) {
				t.Fatalf("calls = %v, want %v", ex.calls, tc.want)
			}
			if res.Checked != len(tc.list) || res.Expired != len(tc.want) || res.Failed != 0 {
				t.Fatalf("res = %+v", res)
			}
		})
	}
}

func TestSweepBoundaryExactlyNow(t *testing.T) {
	ex := &fakeExpirer{}
	res, _ := sweeper(fakeSource{list: []Deployment{{"a", "running", now}}}, ex).Sweep(context.Background())
	if len(ex.calls) != 1 || res.Expired != 1 {
		t.Fatalf("calls=%v res=%+v", ex.calls, res)
	}
}

// Source contract excludes inactive statuses; the sweeper must defend anyway.
func TestSweepSkipsClosedExpiredFailed(t *testing.T) {
	for _, st := range []string{"closed", "expired", "failed"} {
		t.Run(st, func(t *testing.T) {
			ex := &fakeExpirer{}
			res, err := sweeper(fakeSource{list: []Deployment{{"a", st, now.Add(-time.Hour)}}}, ex).Sweep(context.Background())
			if err != nil || len(ex.calls) != 0 || res.Expired != 0 {
				t.Fatalf("calls=%v res=%+v err=%v", ex.calls, res, err)
			}
		})
	}
}

func TestSweepContinuesOnError(t *testing.T) {
	ex := &fakeExpirer{fail: map[string]bool{"a": true}}
	list := []Deployment{{"a", "running", now.Add(-time.Hour)}, {"b", "running", now.Add(-time.Hour)}}
	res, err := sweeper(fakeSource{list: list}, ex).Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ex.calls, []string{"a", "b"}) || res.Failed != 1 || res.Expired != 1 {
		t.Fatalf("calls=%v res=%+v", ex.calls, res)
	}
}

func TestSweepSourceError(t *testing.T) {
	ex := &fakeExpirer{}
	_, err := sweeper(fakeSource{err: errors.New("db down")}, ex).Sweep(context.Background())
	if err == nil || len(ex.calls) != 0 {
		t.Fatalf("err=%v calls=%v", err, ex.calls)
	}
}

func TestSweepRespectsPerDeploymentTTL(t *testing.T) {
	launch := now.Add(-2 * time.Hour)
	list := []Deployment{
		{"short", "running", launch.Add(time.Hour)},
		{"long", "running", launch.Add(72 * time.Hour)},
	}
	ex := &fakeExpirer{}
	sweeper(fakeSource{list: list}, ex).Sweep(context.Background())
	if !reflect.DeepEqual(ex.calls, []string{"short"}) {
		t.Fatalf("calls=%v", ex.calls)
	}
}
