package sandboxapi

import (
	"context"
	"fmt"
	"slices"

	"github.com/causalens-labs/computronium/internal/sandboxdb"
	"github.com/causalens-labs/computronium/internal/sandboxdb/gen"
)

// held is what a kept sandbox that is not busy holds of the capacity: everything while its VM runs, else its disk.
func held(sb gen.Sandbox) Capacity {
	if sb.Running == 0 {
		return Capacity{CPU: 0, MemoryBytes: 0, DiskBytes: sb.DiskBytes}
	}
	return Capacity{CPU: sb.Cpu, MemoryBytes: sb.MemoryBytes, DiskBytes: sb.DiskBytes}
}

// releases is what holds the host, read in one snapshot: a stop or removal ending between separate reads would count
// its VM as held yet no longer releasing, and evict one too many.
type releases struct {
	used Capacity
	// running is VMs per image, as RunningPerImage counts them.
	running map[string]int64
	// idle is the kept sandboxes not busy, least recently used first.
	idle []gen.Sandbox
}

func (s *Service) readReleases(ctx context.Context) (releases, error) {
	var r releases
	tx, err := s.cfg.DB.BeginTx(ctx, nil)
	if err != nil {
		return r, fmt.Errorf("begin read of releases: %w", err)
	}
	defer s.rollback(ctx, tx)
	// The one connection is the transaction's until rollback, so s.q here would deadlock.
	q := s.q.WithTx(tx)
	in, err := q.InUse(ctx)
	if err != nil {
		return r, fmt.Errorf("sum capacity in use: %w", err)
	}
	counts, err := q.RunningPerImage(ctx)
	if err != nil {
		return r, fmt.Errorf("count running commands: %w", err)
	}
	if r.idle, err = q.ReleasableSandboxes(ctx); err != nil {
		return r, fmt.Errorf("list releasable sandboxes: %w", err)
	}
	r.used = Capacity{CPU: in.Cpu, MemoryBytes: in.MemoryBytes, DiskBytes: in.DiskBytes}
	r.running = make(map[string]int64, len(counts))
	for _, c := range counts {
		r.running[c.ImageID] = c.Running
	}
	return r, nil
}

// makeRoom evicts idle kept sandboxes, least recently used first, so that need fits once their releases end: it removes
// stopped ones, then standbys, for disk, and stops standbys for cpu and memory. It evicts nothing when the releases in
// flight already make need fit, or when evicting every idle sandbox but protect would not; stopping is whether need fits
// once releases end, those in flight or these.
func (s *Service) makeRoom(ctx context.Context, need Capacity, protect string) (stopping bool, err error) {
	r, err := s.readReleases(ctx)
	if err != nil {
		return false, err
	}
	free, evictable := s.cfg.Capacity.sub(r.used), Capacity{CPU: 0, MemoryBytes: 0, DiskBytes: 0}
	var standby, stopped []gen.Sandbox
	for _, sb := range r.idle {
		switch {
		case sb.State == sandboxdb.SandboxStopping:
			free = free.add(Capacity{CPU: sb.Cpu, MemoryBytes: sb.MemoryBytes, DiskBytes: 0})
		case sb.State == sandboxdb.SandboxRemoving:
			free = free.add(held(sb))
		case sb.ID == protect:
		case sb.State == sandboxdb.SandboxStandby:
			standby = append(standby, sb)
			evictable = evictable.add(held(sb))
		case sb.State == sandboxdb.SandboxStopped:
			stopped = append(stopped, sb)
			evictable = evictable.add(held(sb))
		}
	}
	if need.within(free) {
		return true, nil
	}
	if !need.within(free.add(evictable)) {
		return false, nil
	}
	for _, sb := range slices.Concat(stopped, standby) {
		if need.DiskBytes <= free.DiskBytes {
			break
		}
		ok, evictErr := s.removeIdle(ctx, sb.ID)
		if evictErr != nil {
			return false, evictErr
		}
		if ok {
			free = free.add(held(sb))
		}
	}
	for _, sb := range standby {
		if need.CPU <= free.CPU && need.MemoryBytes <= free.MemoryBytes {
			break
		}
		ok, evictErr := s.stopStandby(ctx, sb.ID)
		if evictErr != nil {
			return false, evictErr
		}
		if ok {
			free = free.add(Capacity{CPU: sb.Cpu, MemoryBytes: sb.MemoryBytes, DiskBytes: 0})
		}
	}
	return true, nil
}

// freeReplica stops the image's least recently used standby for a command waiting on the image's replicas, unless the
// releases in flight already free one; claimed is the replicas, free or in release, earlier commands of this pass took;
// stopping is whether one is or will be freed that way.
func (s *Service) freeReplica(ctx context.Context, img gen.Image, claimed int64) (stopping bool, err error) {
	r, err := s.readReleases(ctx)
	if err != nil {
		return false, err
	}
	running, lru := r.running[img.ID]+claimed, ""
	for _, sb := range r.idle {
		switch {
		case sb.ImageID != img.ID:
		case sb.State == sandboxdb.SandboxStopping || (sb.State == sandboxdb.SandboxRemoving && sb.Running == 1):
			running--
		case sb.State == sandboxdb.SandboxStandby && lru == "":
			lru = sb.ID
		}
	}
	if running < img.Replicas || lru == "" {
		return running < img.Replicas, nil
	}
	return s.stopStandby(ctx, lru)
}

// stopStandby marks a standby stopping for the sweeper to stop; false when it was no longer a standby.
func (s *Service) stopStandby(ctx context.Context, id string) (bool, error) {
	n, err := s.q.StopStandby(ctx, id)
	if err != nil {
		return false, fmt.Errorf("mark sandbox %s stopping: %w", id, err)
	}
	if n == 0 {
		return false, nil
	}
	s.cfg.Logger.InfoContext(ctx, "stop idle sandbox to make room", "sandbox", id)
	s.sweepSoon()
	return true, nil
}

// removeIdle retires an idle sandbox, standby or stopped, for the sweeper to remove; false when it was no longer idle.
func (s *Service) removeIdle(ctx context.Context, id string) (bool, error) {
	n, err := s.q.RetireIdle(ctx, id)
	if err != nil {
		return false, fmt.Errorf("retire sandbox %s: %w", id, err)
	}
	if n == 0 {
		return false, nil
	}
	s.cfg.Logger.InfoContext(ctx, "remove idle sandbox to make room", "sandbox", id)
	s.sweepSoon()
	return true, nil
}
