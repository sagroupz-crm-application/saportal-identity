package handler

import (
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"identity/services"
)

// ReorderStages persists the complete visible order atomically.
func (h *Handler) ReorderStages(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		IDs []uuid.UUID `json:"ids"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if len(req.IDs) == 0 {
		services.Error(w, r, services.BadRequest("ids must contain every stage"))
		return
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range req.IDs {
		if id == uuid.Nil || seen[id] {
			services.Error(w, r, services.BadRequest("stage ids must be unique and valid"))
			return
		}
		seen[id] = true
	}
	err := h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		var total int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM stage_master WHERE workspace_id=client_workspace_id($1)`, p.OrgID).Scan(&total); err != nil {
			return err
		}
		if total != len(req.IDs) {
			return services.BadRequest("stage list changed; refresh and reorder again")
		}
		for index, id := range req.IDs {
			tag, err := tx.Exec(r.Context(), `UPDATE stage_master SET sort_order=$3,updated_at=now() WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID, index+1)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return services.BadRequest("stage list changed; refresh and reorder again")
			}
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	for index, id := range req.IDs {
		h.DB.Audit(r.Context(), p.OrgID, p.UserID, "stage_master", id, "reorder", "", `{"sort_order":`+strconv.Itoa(index+1)+`}`)
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "reordered"})
}
