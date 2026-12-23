package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// AuditEntry is one row of the audit_log table (ActorName joined from the
// users cache on read; "" when the sub has no cache row).
type AuditEntry struct {
	ID        int64
	At        time.Time
	ActorSub  string
	ActorName string
	Action    string
	Target    string
	Details   map[string]any
}

// AuditQuery filters ListAudit. Zero value lists everything (Limit required).
type AuditQuery struct {
	Actor  string     // substring of actor_sub or cached display_name, case-insensitive
	Action string     // action prefix ('team' matches team.* ; exact strings match themselves)
	Target string     // substring of target, case-insensitive
	From   *time.Time // inclusive
	To     *time.Time // inclusive
	Before int64      // cursor: only rows with id < Before (0 = from the top)
	Limit  int
}

// AppendAudit inserts one audit row. nil details become '{}'.
func (s *Store) AppendAudit(ctx context.Context, actorSub, action, target string, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	b, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("marshal audit details: %w", err)
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO audit_log (actor_sub, action, target, details) VALUES ($1, $2, $3, $4)`,
		actorSub, action, target, b)
	if err != nil {
		return fmt.Errorf("append audit: %w", err)
	}
	return nil
}

// ListAudit returns audit rows newest-first with actor names joined from the
// users cache.
func (s *Store) ListAudit(ctx context.Context, q AuditQuery) ([]AuditEntry, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT a.id, a.at, a.actor_sub, COALESCE(u.display_name, ''), a.action, a.target, a.details
		 FROM audit_log a
		 LEFT JOIN users u ON u.sub = a.actor_sub
		 WHERE ($1 = '' OR position(lower($1) in lower(a.actor_sub)) > 0
		        OR position(lower($1) in lower(COALESCE(u.display_name, ''))) > 0)
		   AND ($2 = '' OR position($2 in a.action) = 1)
		   AND ($3 = '' OR position(lower($3) in lower(a.target)) > 0)
		   AND ($4::timestamptz IS NULL OR a.at >= $4)
		   AND ($5::timestamptz IS NULL OR a.at <= $5)
		   AND ($6::bigint = 0 OR a.id < $6)
		 ORDER BY a.id DESC
		 LIMIT $7`,
		q.Actor, q.Action, q.Target, q.From, q.To, q.Before, q.Limit)
	if err != nil {
		return nil, fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()

	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var details []byte
		if err := rows.Scan(&e.ID, &e.At, &e.ActorSub, &e.ActorName, &e.Action, &e.Target, &details); err != nil {
			return nil, fmt.Errorf("scan audit: %w", err)
		}
		if err := json.Unmarshal(details, &e.Details); err != nil {
			return nil, fmt.Errorf("unmarshal audit details: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
