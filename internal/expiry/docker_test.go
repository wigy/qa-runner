package expiry

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestDockerInventoryListAndRemove(t *testing.T) {
	var calls [][]string
	d := DockerInventory{exec: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		switch {
		case args[0] == "ps":
			return []byte("c1\n"), nil
		case args[0] == "container":
			return []byte("/qa-a|a|2026-01-01T10:00:00.5Z\n"), nil
		case args[0] == "volume" && args[1] == "ls":
			return []byte("v1\n"), nil
		case args[0] == "volume" && args[1] == "inspect":
			return []byte("v1|a|2026-01-01T10:00:00Z\n"), nil
		}
		return nil, nil
	}}
	got, err := d.List(context.Background())
	if err != nil || len(got) != 2 || got[0].ID != "qa-a" || got[0].Kind != KindContainer || got[1].Kind != KindVolume || got[1].DeploymentID != "a" {
		t.Fatalf("err=%v got=%+v", err, got)
	}
	if !strings.Contains(strings.Join(calls[0], " "), "label="+LabelDeployment) {
		t.Fatalf("no label filter: %v", calls[0])
	}
	calls = nil
	d.Remove(context.Background(), Resource{Kind: KindContainer, ID: "qa-a"})
	d.Remove(context.Background(), Resource{Kind: KindVolume, ID: "v1"})
	want := [][]string{{"rm", "-f", "-v", "qa-a"}, {"volume", "rm", "v1"}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls=%v", calls)
	}
	if err := d.Remove(context.Background(), Resource{Kind: KindVolume, ID: "--all"}); err == nil {
		t.Fatal("flag-like name accepted")
	}
}
