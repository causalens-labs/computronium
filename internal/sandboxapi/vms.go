package sandboxapi

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/causalens-labs/computronium/internal/sandboxdb"
)

// VM is a VM holding host capacity: a build's, a running command's, or one a keyed command kept.
type VM struct {
	ID        string     `json:"id"                   doc:"The running command's id, the image's for a build, else the kept VM's"`
	Kind      string     `json:"kind"                 enum:"build,command"`
	State     string     `json:"state"                enum:"active,idle,stopping,stopped" doc:"active: a build or command runs in it. idle: running with nothing to run, kept for its key's next command. stopping: shutting down, keeping its disk. stopped: shut down to make room, only its disk kept"`
	ImageID   string     `json:"image_id"`
	Key       string     `json:"key,omitempty"        doc:"The keep key it serves or is kept for"`
	Resources Resources  `json:"resources"            doc:"Its size; stopped, it holds only its disk"`
	Since     time.Time  `json:"since"                doc:"Active: when it started. Idle or stopped: when its last command ended"`
	ExpiresAt *time.Time `json:"expires_at,omitempty" doc:"When an idle or stopped VM is removed"`
}

// vmList is small, as each VM holds host capacity, so it is not paginated (ADR 0010).
type vmList struct {
	Total Resources `json:"total"`
	InUse Resources `json:"in_use" doc:"As GET /api/capacity: the listed VMs plus kept VMs being removed"`
	Items []VM      `json:"items"  doc:"Active, then idle, then stopped; the latest first within each. A kept VM being removed is left out"`
}

func (s *Service) listVMs(ctx context.Context, _ *struct{}) (*struct{ Body vmList }, error) {
	images, err := s.q.ListImages(ctx)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list images: %w", err))
	}
	// No command ends in the future, so this lists only open ones.
	cmds, err := s.q.ActiveCommands(ctx, nullable(sandboxdb.Timestamp(time.Now().Add(24*time.Hour))))
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list active commands: %w", err))
	}
	kept, err := s.q.ListSandboxes(ctx)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list sandboxes: %w", err))
	}
	used, err := s.inUse(ctx)
	if err != nil {
		return nil, fail(ctx, err)
	}
	size, key := map[string]Resources{}, map[string]string{}
	items := []VM{}
	for _, i := range images {
		size[i.ID] = resources(Capacity{CPU: i.Cpu, MemoryBytes: i.MemoryBytes, DiskBytes: i.DiskBytes})
		if i.State == sandboxdb.ImageBuilding {
			items = append(items, VM{ID: i.ID, Kind: "build", State: "active", ImageID: i.ID, Key: "", Resources: size[i.ID], Since: parseTime(i.UpdatedAt), ExpiresAt: nil})
		}
	}
	for _, sb := range kept {
		key[sb.ID] = sb.Key
	}
	// A busy kept VM, or one whose command is still recorded running, is that command's, listed here alone.
	running := map[string]bool{}
	for _, c := range cmds {
		if c.State == sandboxdb.CommandRunning {
			running[c.SandboxID.String] = true
			items = append(items, VM{ID: c.ID, Kind: "command", State: "active", ImageID: c.ImageID, Key: key[c.SandboxID.String], Resources: size[c.ImageID], Since: parseTime(c.StartedAt.String), ExpiresAt: nil})
		}
	}
	for _, sb := range kept {
		if state := keptState(sb.State); state != "" && !running[sb.ID] {
			items = append(items, VM{ID: sb.ID, Kind: "command", State: state, ImageID: sb.ImageID, Key: sb.Key, Resources: sandboxView(sb).Resources, Since: parseTime(sb.LastUsed), ExpiresAt: parseNullTime(sb.ExpiresAt)})
		}
	}
	rank := map[string]int{"active": 0, "idle": 1, "stopping": 2, "stopped": 3}
	slices.SortFunc(items, func(a, b VM) int {
		return cmp.Or(cmp.Compare(rank[a.State], rank[b.State]), b.Since.Compare(a.Since), cmp.Compare(a.ID, b.ID))
	})
	return &struct{ Body vmList }{vmList{Total: resources(s.cfg.Capacity), InUse: resources(used), Items: items}}, nil
}

// keptState is a kept VM's state as a VM, empty while busy or being removed.
func keptState(state string) string {
	return map[string]string{sandboxdb.SandboxStandby: "idle", sandboxdb.SandboxStopping: "stopping", sandboxdb.SandboxStopped: "stopped"}[state]
}
