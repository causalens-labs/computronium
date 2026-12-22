package sandboxapi

import (
	"context"
	"fmt"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/causalens-labs/computronium/internal/sandboxdb"
	"github.com/causalens-labs/computronium/internal/sandboxdb/gen"
)

// Sandbox is a VM a keyed command kept for its key's next command.
type Sandbox struct {
	ID             string     `json:"id"`
	Key            string     `json:"key"`
	ImageID        string     `json:"image_id"`
	Build          int64      `json:"build" doc:"The image's build it booted from"`
	State          string     `json:"state" enum:"busy,standby,stopping,stopped,removing" doc:"busy: a command runs in it. standby: idle and running. stopping: being stopped to make room for queued work, because its escalation ended or on request. stopped: idle with only its disk kept, booted again by its key's next command. removing: being deleted"`
	Resources      Resources  `json:"resources" doc:"Its VM's size; stopped, it holds only its disk of the capacity"`
	CreatedAt      time.Time  `json:"created_at"`
	BootedAt       time.Time  `json:"booted_at" doc:"When its VM last booted: created, or booted again from its disk after a stop"`
	Runs           int64      `json:"runs" doc:"How many commands its VM took"`
	RunsSinceBoot  int64      `json:"runs_since_boot" doc:"How many commands its VM took since booted_at"`
	LastUsed       time.Time  `json:"last_used" doc:"When a command last took or left it; the least recently used idle VMs are stopped or removed first to make room"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty" doc:"When an idle one is removed; unset while busy"`
	EscalatedUntil *time.Time `json:"escalated_until,omitempty" doc:"When the escalation it is bound to ends, stopping it if idle; unset without one"`
}

func sandboxView(sb gen.Sandbox) Sandbox {
	return Sandbox{
		ID: sb.ID, Key: sb.Key, ImageID: sb.ImageID, Build: sb.Build, State: sb.State,
		Resources: resources(Capacity{CPU: sb.Cpu, MemoryBytes: sb.MemoryBytes, DiskBytes: sb.DiskBytes}),
		CreatedAt: parseTime(sb.CreatedAt), BootedAt: parseTime(sb.BootedAt), Runs: sb.Runs, RunsSinceBoot: sb.RunsSinceBoot, LastUsed: parseTime(sb.LastUsed), ExpiresAt: parseNullTime(sb.ExpiresAt),
		EscalatedUntil: parseNullTime(sb.EscalatedUntil),
	}
}

// sandboxList is small, as each kept VM holds host capacity, so it is not paginated (ADR 0010).
type sandboxList struct {
	Items []Sandbox `json:"items"`
}

func (s *Service) listSandboxes(ctx context.Context, _ *struct{}) (*struct{ Body sandboxList }, error) {
	rows, err := s.q.ListSandboxes(ctx)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list sandboxes: %w", err))
	}
	items := make([]Sandbox, len(rows))
	for i, r := range rows {
		items[i] = sandboxView(r)
	}
	return &struct{ Body sandboxList }{sandboxList{Items: items}}, nil
}

// evictSandbox retires an idle kept VM for the sweeper to remove; a busy or stopping one is refused. Evicting one being
// removed answers the same.
func (s *Service) evictSandbox(ctx context.Context, in *idIn) (*struct{ Body Sandbox }, error) {
	n, err := s.q.RetireIdle(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("retire sandbox: %w", err))
	}
	sb, err := s.q.GetSandbox(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "sandbox"))
	}
	switch {
	case n > 0 || sb.State == sandboxdb.SandboxRemoving:
		s.sweepSoon()
		return &struct{ Body Sandbox }{sandboxView(sb)}, nil
	case sb.State == sandboxdb.SandboxStopping:
		return nil, huma.Error409Conflict("sandbox is stopping; evict it once it stopped")
	}
	return nil, huma.Error409Conflict("sandbox is busy running a command")
}

// stopSandbox marks an idle running kept VM for the sweeper to stop, keeping its disk for its key's next command to boot;
// a busy one is refused and one being removed is gone. Stopping one stopping or stopped answers the same.
func (s *Service) stopSandbox(ctx context.Context, in *idIn) (*struct{ Body Sandbox }, error) {
	n, err := s.q.StopStandby(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("stop sandbox: %w", err))
	}
	sb, err := s.q.GetSandbox(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "sandbox"))
	}
	switch {
	case n > 0:
		s.cfg.Logger.InfoContext(ctx, "stop idle sandbox on request", "sandbox", in.ID)
		s.sweepSoon()
		return &struct{ Body Sandbox }{sandboxView(sb)}, nil
	case sb.State == sandboxdb.SandboxStopping || sb.State == sandboxdb.SandboxStopped:
		return &struct{ Body Sandbox }{sandboxView(sb)}, nil
	case sb.State == sandboxdb.SandboxRemoving:
		return nil, huma.Error404NotFound("sandbox is being removed")
	}
	return nil, huma.Error409Conflict("sandbox is busy running a command")
}
