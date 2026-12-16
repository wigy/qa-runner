package expiry

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// LabelDeployment is the label written by the Deployment Manager on every
// container (app and sidecars) and volume it creates.
const LabelDeployment = "qa-runner.deployment"

type execFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

func defaultExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// DockerInventory lists and removes labelled containers and volumes using
// the docker CLI. Unlabelled objects are never listed or removed.
type DockerInventory struct {
	exec execFunc // nil = docker binary
}

func (d DockerInventory) run(ctx context.Context, args ...string) ([]byte, error) {
	if d.exec != nil {
		return d.exec(ctx, "docker", args...)
	}
	return defaultExec(ctx, "docker", args...)
}

// List returns all containers (any state) and volumes that carry the
// deployment label.
func (d DockerInventory) List(ctx context.Context) ([]Resource, error) {
	filter := "label=" + LabelDeployment
	var out []Resource
	idx := fmt.Sprintf(`{{index .Config.Labels %q}}`, LabelDeployment)
	cs, err := d.listKind(ctx, KindContainer,
		[]string{"ps", "-a", "-q", "--filter", filter},
		[]string{"container", "inspect", "--format", "{{.Name}}|" + idx + "|{{.Created}}"})
	if err != nil {
		return nil, err
	}
	out = append(out, cs...)
	vidx := fmt.Sprintf(`{{index .Labels %q}}`, LabelDeployment)
	vs, err := d.listKind(ctx, KindVolume,
		[]string{"volume", "ls", "-q", "--filter", filter},
		[]string{"volume", "inspect", "--format", "{{.Name}}|" + vidx + "|{{.CreatedAt}}"})
	if err != nil {
		return nil, err
	}
	return append(out, vs...), nil
}

func (d DockerInventory) listKind(ctx context.Context, kind string, listArgs, inspectArgs []string) ([]Resource, error) {
	b, err := d.run(ctx, listArgs...)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(b))
	if len(ids) == 0 {
		return nil, nil
	}
	b, err = d.run(ctx, append(inspectArgs, ids...)...)
	if err != nil {
		return nil, err
	}
	var out []Resource
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		parts := strings.Split(strings.TrimSpace(line), "|")
		if len(parts) != 3 {
			continue
		}
		name, dep := strings.TrimPrefix(parts[0], "/"), parts[1]
		if name == "" || dep == "" {
			continue // not ours or unattributable
		}
		created, err := time.Parse(time.RFC3339Nano, parts[2])
		if err != nil {
			continue // unknown age: never treat as old
		}
		out = append(out, Resource{Kind: kind, ID: name, DeploymentID: dep, CreatedAt: created})
	}
	return out, nil
}

// Remove force-removes a container or removes a volume by name.
func (d DockerInventory) Remove(ctx context.Context, r Resource) error {
	if r.ID == "" || strings.HasPrefix(r.ID, "-") {
		return fmt.Errorf("invalid %s name %q", r.Kind, r.ID)
	}
	switch r.Kind {
	case KindContainer:
		_, err := d.run(ctx, "rm", "-f", "-v", r.ID)
		return err
	case KindVolume:
		_, err := d.run(ctx, "volume", "rm", r.ID)
		return err
	}
	return fmt.Errorf("not a docker resource: %q", r.Kind)
}

// Inventory combines Docker and workspace inventories.
type Inventory struct {
	Docker    DockerInventory
	Workspace WorkspaceInventory
}

// List returns docker and workspace resources.
func (i Inventory) List(ctx context.Context) ([]Resource, error) {
	out, err := i.Docker.List(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := i.Workspace.List(ctx)
	if err != nil {
		return nil, err
	}
	return append(out, ws...), nil
}

// Remove dispatches by kind.
func (i Inventory) Remove(ctx context.Context, r Resource) error {
	if r.Kind == KindWorkspace {
		return i.Workspace.Remove(ctx, r)
	}
	return i.Docker.Remove(ctx, r)
}
