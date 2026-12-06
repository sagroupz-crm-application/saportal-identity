// Package handler — audit.go: read-only audit trail query for administrators.
// Every write-side service appends rows via services.Pool.Audit; this endpoint
// exposes them with actor/entity filters for the Audit Logs screen.
package handler

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"identity/services"
)

func auditJSONOutput(value *string) *string {
	if value == nil {
		return nil
	}
	redacted := services.RedactAuditJSON(*value)
	if redacted == "" {
		return nil
	}
	return &redacted
}

// ListAudit returns audit rows newest-first. Filters: entity, entity_id,
// actor_id (user), action, from, to. Restricted to admin-tier roles.
func (h *Handler) ListAudit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	rows, err := h.DB.Query(r.Context(), `
		SELECT a.id, a.at, a.entity, a.entity_id, a.action, a.actor_id,
		       COALESCE(u.name,''), a.old_val::text, a.new_val::text, host(a.ip_address)
		FROM audit_logs a
		LEFT JOIN users u ON u.id = a.actor_id
		WHERE org_in_subtree(a.org_id, $1)
		  AND ($2::text = '' OR a.entity = $2)
		  AND ($3::text = '' OR a.entity_id = NULLIF($3,'')::uuid)
		  AND ($4::text = '' OR a.actor_id = NULLIF($4,'')::uuid)
		  AND ($5::text = '' OR a.action ILIKE '%' || $5 || '%')
		  AND ($6::text = '' OR a.at::date >= $6::date)
		  AND ($7::text = '' OR a.at::date <= $7::date)
		ORDER BY a.at DESC, a.id DESC LIMIT $8 OFFSET $9`,
		p.OrgID, q.Get("entity"), q.Get("entity_id"), q.Get("actor_id"),
		q.Get("action"), q.Get("from"), q.Get("to"), pg.Limit, pg.Offset)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var at time.Time
		var entity string
		var entityID, actorID *uuid.UUID
		var action, actorName string
		var oldVal, newVal, ipAddress *string
		if err := rows.Scan(&id, &at, &entity, &entityID, &action, &actorID,
			&actorName, &oldVal, &newVal, &ipAddress); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{
			"id": id, "at": at, "entity": entity, "entity_id": entityID,
			"action": action, "actor_id": actorID, "actor_name": actorName,
			"old_val": auditJSONOutput(oldVal), "new_val": auditJSONOutput(newVal), "ip_address": ipAddress,
		})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}
