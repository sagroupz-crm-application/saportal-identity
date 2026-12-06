package handler

import (
	"net/http"

	"github.com/google/uuid"
	"identity/services"
)

type moveUnitRequest struct {
	ParentID *uuid.UUID `json:"parent_id"`
}

// MoveUnit supports drag-and-drop including an explicit move to the root.
// Validation and mutation run in one workspace-scoped transaction.
func (h *Handler) MoveUnit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id, err := uuid.Parse(services.IDFromPath(r, "id"))
	if err != nil {
		services.Error(w, r, services.BadRequest("invalid unit id"))
		return
	}
	var req moveUnitRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.ParentID != nil && *req.ParentID == uuid.Nil {
		services.Error(w, r, services.BadRequest("invalid parent unit"))
		return
	}
	if req.ParentID != nil && *req.ParentID == id {
		services.Error(w, r, services.BadRequest("a unit cannot be its own parent"))
		return
	}
	err = h.DB.OrgTx(r.Context(), p.OrgID, p.UserID, func(tx services.Querier) error {
		var exists bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM organization_units WHERE id=$1 AND workspace_id=client_workspace_id($2))`, id, p.OrgID).Scan(&exists); err != nil || !exists {
			return services.NotFound("unit not found")
		}
		if req.ParentID != nil {
			var valid, cycle bool
			if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM organization_units WHERE id=$2 AND workspace_id=client_workspace_id($3)),
				EXISTS(WITH RECURSIVE down AS (SELECT id FROM organization_units WHERE id=$1 AND workspace_id=client_workspace_id($3)
				UNION ALL SELECT ou.id FROM organization_units ou JOIN down d ON ou.parent_id=d.id WHERE ou.workspace_id=client_workspace_id($3)) SELECT 1 FROM down WHERE id=$2)`,
				id, *req.ParentID, p.OrgID).Scan(&valid, &cycle); err != nil {
				return err
			}
			if !valid {
				return services.BadRequest("parent unit must be in the same workspace")
			}
			if cycle {
				return services.BadRequest("parent would create a hierarchy cycle")
			}
		}
		tag, err := tx.Exec(r.Context(), `UPDATE organization_units SET parent_id=$3,updated_at=now() WHERE id=$1 AND workspace_id=client_workspace_id($2)`, id, p.OrgID, req.ParentID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return services.NotFound("unit not found")
		}
		return nil
	})
	if err != nil {
		services.Error(w, r, err)
		return
	}
	newValue := `{"parent_id":null}`
	if req.ParentID != nil {
		newValue = `{"parent_id":"` + req.ParentID.String() + `"}`
	}
	h.DB.Audit(r.Context(), p.OrgID, p.UserID, "organization_unit", id, "moved", "", newValue)
	services.JSON(w, http.StatusOK, map[string]any{"status": "moved", "parent_id": req.ParentID})
}
