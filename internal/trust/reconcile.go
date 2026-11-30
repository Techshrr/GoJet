package trust

import (
	"context"
	"crypto/sha256"
	"fmt"
	"errors"
	"strings"
	"time"
)

// ReconcileDestinationScans discovers committed links independently of HTTP
// requests. A worker restart therefore cannot strand a newly created/edited
// link, and existing installations recover links that were never queued.
func (s *Store) ReconcileDestinationScans(ctx context.Context, policy, actor string, now time.Time, limit int) (int, error) {
	policy, actor = strings.TrimSpace(policy), strings.TrimSpace(actor)
	if s == nil || s.db == nil || policy == "" || len(policy) > 64 || actor == "" || len(actor) > 128 || limit < 1 || limit > 500 || now.IsZero() {
		return 0, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT l.workspace_id,l.id,l.risk_fingerprint,COALESCE(s.id,0)
FROM links l
LEFT JOIN destination_risk_scans s ON s.id=(
  SELECT MAX(q.id) FROM destination_risk_scans q
  WHERE q.link_id=l.id AND q.risk_fingerprint=l.risk_fingerprint AND q.policy_version=?)
LEFT JOIN destination_risk_decisions d ON d.scan_id=s.id
WHERE l.deleted_at IS NULL AND l.status='active' AND (
  s.id IS NULL
  OR (s.status='failed' AND s.updated_at<=?)
  OR (s.status='completed' AND (
    (d.state='allow' AND d.valid_until<=DATE_ADD(?, INTERVAL LEAST(60,GREATEST(1,TIMESTAMPDIFF(SECOND,d.decided_at,d.valid_until) DIV 5)) SECOND))
    OR ((d.state='unknown' OR (d.state='review' AND d.reason_category IN ('provider-unavailable','provider-unknown','provider-incomplete'))) AND d.decided_at<=?))))
ORDER BY l.id LIMIT ?`, policy, now.Add(-5*time.Minute), now, now.Add(-time.Minute), limit)
	if err != nil { return 0, err }
	type candidate struct { workspace, fingerprint string; linkID, previous uint64 }
	items := []candidate{}
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.workspace, &c.linkID, &c.fingerprint, &c.previous); err != nil { rows.Close(); return 0, err }
		items = append(items, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil { return 0, err }
	created := 0
	var firstErr error
	for _, c := range items {
		// The predecessor makes retries/renewals unique while concurrent workers
		// proposing the same transition share the database idempotency key.
		key := fmt.Sprintf("auto-%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s:%s:%d", c.workspace, c.linkID, c.fingerprint, policy, c.previous))))
		kind := ScanRequestInitial
		if c.previous != 0 { kind = ScanRequestRescan }
		result, err := s.EnqueueDestinationScan(ctx, EnqueueDestinationScanInput{
			WorkspaceID: c.workspace, LinkID: c.linkID, RiskFingerprint: c.fingerprint,
			PolicyVersion: policy, RequestKind: kind, IdempotencyKey: key,
			ActorID: actor, CorrelationID: key,
		})
		if errors.Is(err, ErrStaleFingerprint) || errors.Is(err, ErrNotFound) { continue }
		if err != nil { if firstErr == nil { firstErr = err }; continue }
		if result.Created { created++ }
	}
	return created, firstErr
}
