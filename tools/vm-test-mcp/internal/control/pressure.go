package control

import (
	"os"
	"path/filepath"
)

// Executions and evidence whose summaries have expired participate in the same
// ordering. A pin protects its object without changing the age of other objects.
func (s *Server) reclaimPressure() error {
	rows, err := s.db.QueryContext(s.ctx, `SELECT id,kind FROM (
 SELECT id,'execution' AS kind,(state='finished' AND json_extract(body,'$.conclusion')='passed') AS success,julianday(ended) AS age
 FROM executions e WHERE settled=1 AND ended IS NOT NULL
 AND (COALESCE(json_extract(body,'$.purged'),0)=0 OR EXISTS(SELECT 1 FROM evidence a WHERE a.task_id=e.id AND a.pinned=0))
 UNION ALL
 SELECT id,'evidence' AS kind,success,julianday(expires)-CASE WHEN success=1 THEN ? ELSE ? END AS age FROM evidence a
 WHERE protected=0 AND pinned=0 AND NOT EXISTS(SELECT 1 FROM executions e WHERE e.id=a.task_id)
 ) ORDER BY success DESC,age,id LIMIT 128`, s.cfg.Storage.SuccessDays, s.cfg.Storage.FailureDays)
	if err != nil {
		return err
	}
	type candidate struct{ id, kind string }
	candidates := []candidate{}
	for rows.Next() {
		var c candidate
		if err = rows.Scan(&c.id, &c.kind); err != nil {
			break
		}
		candidates = append(candidates, c)
	}
	scanErr := rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if scanErr != nil {
		return scanErr
	}
	used, err := s.evidenceUsage()
	if err != nil || used <= s.cfg.Storage.LowWaterBytes {
		return err
	}
	for _, c := range candidates {
		if c.kind == "execution" {
			before, err := s.executionBytes(c.id, map[[2]uint64]bool{})
			if err != nil {
				return err
			}
			s.mu.Lock()
			t, err := s.task(c.id)
			if err == nil && !s.performancePending[c.id].IsZero() {
				s.mu.Unlock()
				continue
			}
			if err == nil {
				err = s.purge(t)
			}
			s.mu.Unlock()
			if err != nil {
				return err
			}
			after, err := directoryBytes(filepath.Join(s.root.Path, "tasks", c.id), true, map[[2]uint64]bool{})
			if err != nil {
				return err
			}
			used -= before - after
		} else {
			s.evidenceMu.Lock()
			a, loadErr := s.db.evidence(s.ctx, c.id)
			if loadErr == nil && !a.Pinned {
				err = s.root.Remove(a.Path)
				if err == nil {
					used -= a.Size
				} else if os.IsNotExist(err) {
					err = nil
				}
				if err == nil {
					_, err = s.db.ExecContext(s.ctx, "DELETE FROM evidence WHERE id=? AND pinned=0 AND protected=0", c.id)
				}
			}
			s.evidenceMu.Unlock()
		}
		if err != nil {
			return err
		}
		if used <= s.cfg.Storage.LowWaterBytes {
			used, err = s.evidenceUsage()
			if err != nil || used <= s.cfg.Storage.LowWaterBytes {
				return err
			}
		}
	}
	return nil
}
