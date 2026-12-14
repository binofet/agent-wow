package modrt

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	modrunner "github.com/agent-wow/agent-wow/pkg/modules/runner"
)

// Module containers come down in parallel, each with its own limit. One
// shared 30-second budget for ~15 modules taken one after another ran out on
// a loaded host, and every module after that stayed running (K2: 5-10
// orphaned containers per stopped client).
var (
	moduleDownLimit    = 20 * time.Second
	moduleRemoveLimit  = 10 * time.Second
	moduleDownParallel = 8
)

func (m *Manager) Stop() {
	m.stopOnce.Do(func() { m.mu.Lock(); m.closing = true; m.mu.Unlock(); m.cancel() })
}

func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		m.Stop()
		for _, inst := range m.instances {
			if inst.server != nil {
				inst.server.Stop()
			}
			if inst.conn != nil {
				_ = inst.conn.Close()
			}
		}
		m.wg.Wait()
		// Workers have stopped. Release packets canceled by explicit shutdown
		// even if a caller retains the closed Manager for diagnostics.
		m.mu.Lock()
		for _, inst := range m.instances {
			inst.queue, inst.queueHead, inst.queuedBytes = nil, 0, 0
		}
		m.mu.Unlock()
		m.closeErr = errors.Join(m.closeErr, m.downModules())
		if m.dir != "" {
			m.closeErr = errors.Join(m.closeErr, os.RemoveAll(m.dir))
		}
	})
	return m.closeErr
}

// downModules stops and removes every module container this manager tried to
// start. A module whose orderly down fails has its containers force-removed.
// Only containers that may still be running are reported as errors.
func (m *Manager) downModules() error {
	var (
		mu   sync.Mutex
		errs error
		wg   sync.WaitGroup
	)
	slots := make(chan struct{}, moduleDownParallel)
	for _, name := range m.order {
		inst := m.instances[name]
		if inst == nil || !inst.attempted {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			err := m.downModule(name, inst.launch)
			mu.Lock()
			errs = errors.Join(errs, err)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return errs
}

func (m *Manager) downModule(name string, launch modrunner.Launch) error {
	ctx, cancel := context.WithTimeout(context.Background(), moduleDownLimit)
	err := m.runner.Down(ctx, launch)
	cancel()
	if err == nil {
		m.logger.Info("module stopped and removed", "module", name, "project", launch.Project)
		return nil
	}
	remover, ok := m.runner.(modrunner.ForceRemover)
	if !ok {
		m.logger.Warn("module down failed", "module", name, "project", launch.Project, "error", err)
		return err
	}
	ctx, cancel = context.WithTimeout(context.Background(), moduleRemoveLimit)
	removed, removeErr := remover.ForceRemove(ctx, launch)
	cancel()
	if removeErr != nil {
		m.logger.Warn("module containers may still be running", "module", name, "project", launch.Project, "down_error", err, "remove_error", removeErr)
		return errors.Join(err, removeErr)
	}
	m.logger.Warn("module down failed; containers force-removed", "module", name, "project", launch.Project, "removed", removed, "down_error", err)
	return nil
}
