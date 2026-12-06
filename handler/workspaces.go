// Package handler — workspaces.go: client profile, platform onboarding and
// fully dynamic hierarchy levels, organization units and user memberships.
package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
	"identity/services"
)

func (h *Handler) isPlatformAdmin(r *http.Request) bool {
	p, _ := services.FromContext(r.Context())
	var ok bool
	_ = h.DB.QueryRow(r.Context(), `SELECT is_platform_admin FROM users WHERE id=$1 AND workspace_id=client_workspace_id($2)`, p.UserID, p.OrgID).Scan(&ok)
	return ok
}

func (h *Handler) GetWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var id uuid.UUID
	var code, name, status string
	var settings json.RawMessage
	err := h.DB.QueryRow(r.Context(), `SELECT cw.id,cw.code,cw.name,cw.status,cw.settings
		FROM client_workspaces cw WHERE cw.id=client_workspace_id($1)`, p.OrgID).Scan(&id, &code, &name, &status, &settings)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "code": code, "name": name, "status": status, "settings": settings, "is_platform_admin": h.isPlatformAdmin(r)}})
}

func (h *Handler) UpdateWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Name     *string         `json:"name"`
		Settings *map[string]any `json:"settings"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		services.Error(w, r, services.BadRequest("workspace name cannot be empty"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE client_workspaces SET name=COALESCE($2,name),
		settings=COALESCE($3,settings),updated_at=now() WHERE id=client_workspace_id($1)`, p.OrgID, req.Name, req.Settings)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("workspace not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (h *Handler) ListWorkspaces(w http.ResponseWriter, r *http.Request) {
	if !h.isPlatformAdmin(r) {
		services.Error(w, r, services.Forbidden("platform administrator required"))
		return
	}
	rows, err := h.DB.Query(r.Context(), `SELECT cw.id,cw.code,cw.name,cw.status,cw.settings,cw.created_at,
		(SELECT count(*) FROM users u WHERE u.workspace_id=cw.id) AS users
		FROM client_workspaces cw ORDER BY cw.created_at DESC`)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var code, name, status string
		var settings json.RawMessage
		var created any
		var users int
		if err := rows.Scan(&id, &code, &name, &status, &settings, &created, &users); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "code": code, "name": name, "status": status, "settings": settings, "created_at": created, "user_count": users})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) CreateWorkspace(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		Code, Name, AdminName, AdminEmail, Password string
		Settings                                    map[string]any `json:"settings"`
	}
	// Explicit field tags keep unknown fields rejected by the shared decoder.
	var body struct {
		Code       string         `json:"code"`
		Name       string         `json:"name"`
		AdminName  string         `json:"admin_name"`
		AdminEmail string         `json:"admin_email"`
		Password   string         `json:"password"`
		Settings   map[string]any `json:"settings"`
	}
	if err := services.Decode(r, &body); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Code, req.Name, req.AdminName, req.AdminEmail, req.Password, req.Settings = body.Code, body.Name, body.AdminName, body.AdminEmail, body.Password, body.Settings
	if err := h.PasswordPolicy.Validate(body.Password); err != nil {
		services.Error(w, r, services.BadRequest(err.Error()))
		return
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte(normalizePassword(body.Password)), bcrypt.DefaultCost)
	var raw json.RawMessage
	err := h.DB.QueryRow(r.Context(), `SELECT create_client_workspace($1,$2,$3,$4,$5,$6,COALESCE($7,'{}'::jsonb))`,
		p.UserID, body.Code, body.Name, body.AdminName, body.AdminEmail, string(hash), body.Settings).Scan(&raw)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"data": raw, "temporary_password": body.Password})
}

func (h *Handler) ListHierarchyLevels(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT id,name,code,rank,is_active FROM hierarchy_levels
		WHERE workspace_id=client_workspace_id($1) ORDER BY rank,name`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var name, code string
		var rank int
		var active bool
		if err := rows.Scan(&id, &name, &code, &rank, &active); err != nil {
			services.Error(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": id, "name": name, "code": code, "rank": rank, "is_active": active})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type levelRequest struct {
	Name     string `json:"name"`
	Code     string `json:"code"`
	Rank     *int   `json:"rank"`
	IsActive *bool  `json:"is_active"`
}

func (h *Handler) CreateHierarchyLevel(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req levelRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	req.Name, req.Code = strings.TrimSpace(req.Name), strings.ToLower(strings.TrimSpace(req.Code))
	rank := 0
	if req.Rank != nil {
		rank = *req.Rank
	}
	if req.Name == "" || req.Code == "" || rank < 1 {
		services.Error(w, r, services.BadRequest("name, code and a positive rank are required"))
		return
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO hierarchy_levels(workspace_id,name,code,rank)
		VALUES(client_workspace_id($1),$2,$3,$4) RETURNING id`, p.OrgID, req.Name, req.Code, rank).Scan(&id)
	if err != nil {
		services.Error(w, r, services.Conflict("level code or rank already exists"))
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}
func (h *Handler) UpdateHierarchyLevel(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req levelRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE hierarchy_levels SET name=COALESCE(NULLIF($3,''),name),
		rank=COALESCE($4,rank),is_active=COALESCE($5,is_active),updated_at=now()
		WHERE id=$1 AND workspace_id=client_workspace_id($2)`, services.IDFromPath(r, "id"), p.OrgID, req.Name, req.Rank, req.IsActive)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("hierarchy level not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
func (h *Handler) DeleteHierarchyLevel(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM hierarchy_levels WHERE id=$1 AND workspace_id=client_workspace_id($2)`, services.IDFromPath(r, "id"), p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("hierarchy level not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) ListUnits(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT ou.id,ou.parent_id,ou.level_id,hl.name,ou.manager_id,u.name,
		ou.name,ou.code,ou.settings,ou.is_active,(SELECT count(*) FROM user_unit_memberships m WHERE m.unit_id=ou.id)
		FROM organization_units ou LEFT JOIN hierarchy_levels hl ON hl.id=ou.level_id LEFT JOIN users u ON u.id=ou.manager_id
		WHERE ou.workspace_id=client_workspace_id($1) ORDER BY ou.name`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, parent, level, manager *uuid.UUID
		var levelName, managerName *string
		var name, code string
		var settings json.RawMessage
		var active bool
		var members int
		// id is never null; scan it separately to keep optional parent fields typed.
		var unitID uuid.UUID
		if err := rows.Scan(&unitID, &parent, &level, &levelName, &manager, &managerName, &name, &code, &settings, &active, &members); err != nil {
			services.Error(w, r, err)
			return
		}
		id = &unitID
		out = append(out, map[string]any{"id": id, "parent_id": parent, "level_id": level, "level_name": levelName, "manager_id": manager, "manager_name": managerName, "name": name, "code": code, "settings": settings, "is_active": active, "member_count": members})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}

type unitRequest struct {
	Name      string          `json:"name"`
	Code      string          `json:"code"`
	ParentID  *uuid.UUID      `json:"parent_id"`
	LevelID   *uuid.UUID      `json:"level_id"`
	ManagerID *uuid.UUID      `json:"manager_id"`
	Settings  *map[string]any `json:"settings"`
	IsActive  *bool           `json:"is_active"`
}

func validUnitRefs(org uuid.UUID, parent, level, manager *uuid.UUID) string {
	// Validation is performed as one SQL predicate in each mutation; this helper
	// only rejects nil UUIDs before a query is sent.
	if parent != nil && *parent == uuid.Nil || level != nil && *level == uuid.Nil || manager != nil && *manager == uuid.Nil {
		return "invalid hierarchy reference"
	}
	return ""
}
func (h *Handler) CreateUnit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req unitRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	if msg := validUnitRefs(p.OrgID, req.ParentID, req.LevelID, req.ManagerID); msg != "" {
		services.Error(w, r, services.BadRequest(msg))
		return
	}
	req.Name, req.Code = strings.TrimSpace(req.Name), strings.ToLower(strings.TrimSpace(req.Code))
	if req.Name == "" || req.Code == "" {
		services.Error(w, r, services.BadRequest("name and code are required"))
		return
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO organization_units(workspace_id,name,code,parent_id,level_id,manager_id,settings)
		SELECT client_workspace_id($1),$2,$3,$4,$5,$6,COALESCE($7,'{}'::jsonb)
		WHERE ($4::uuid IS NULL OR EXISTS(SELECT 1 FROM organization_units x WHERE x.id=$4 AND x.workspace_id=client_workspace_id($1)))
		  AND ($5::uuid IS NULL OR EXISTS(SELECT 1 FROM hierarchy_levels x WHERE x.id=$5 AND x.workspace_id=client_workspace_id($1)))
		  AND ($6::uuid IS NULL OR EXISTS(SELECT 1 FROM users x WHERE x.id=$6 AND x.workspace_id=client_workspace_id($1))) RETURNING id`,
		p.OrgID, req.Name, req.Code, req.ParentID, req.LevelID, req.ManagerID, req.Settings).Scan(&id)
	if err != nil {
		if err == pgx.ErrNoRows {
			services.Error(w, r, services.BadRequest("invalid unit or a reference outside your workspace"))
		} else {
			services.Error(w, r, err)
		}
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}
func (h *Handler) UpdateUnit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req unitRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	id := services.IDFromPath(r, "id")
	if req.ParentID != nil {
		var cycle bool
		_ = h.DB.QueryRow(r.Context(), `WITH RECURSIVE down AS(SELECT id FROM organization_units WHERE id=$1
		UNION ALL SELECT ou.id FROM organization_units ou JOIN down d ON ou.parent_id=d.id) SELECT EXISTS(SELECT 1 FROM down WHERE id=$2)`, id, *req.ParentID).Scan(&cycle)
		if cycle {
			services.Error(w, r, services.BadRequest("parent would create a hierarchy cycle"))
			return
		}
	}
	tag, err := h.DB.Exec(r.Context(), `UPDATE organization_units ou SET name=COALESCE(NULLIF($3,''),name),parent_id=COALESCE($4,parent_id),
		level_id=COALESCE($5,level_id),manager_id=COALESCE($6,manager_id),settings=COALESCE($7,settings),is_active=COALESCE($8,is_active),updated_at=now()
		WHERE ou.id=$1 AND ou.workspace_id=client_workspace_id($2)
		  AND ($4::uuid IS NULL OR EXISTS(SELECT 1 FROM organization_units x WHERE x.id=$4 AND x.workspace_id=ou.workspace_id))
		  AND ($5::uuid IS NULL OR EXISTS(SELECT 1 FROM hierarchy_levels x WHERE x.id=$5 AND x.workspace_id=ou.workspace_id))
		  AND ($6::uuid IS NULL OR EXISTS(SELECT 1 FROM users x WHERE x.id=$6 AND x.workspace_id=ou.workspace_id))`, id, p.OrgID, req.Name, req.ParentID, req.LevelID, req.ManagerID, req.Settings, req.IsActive)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("unit not found or invalid reference"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated"})
}
func (h *Handler) DeleteUnit(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM organization_units WHERE id=$1 AND workspace_id=client_workspace_id($2)
		AND NOT EXISTS(SELECT 1 FROM organization_units child WHERE child.parent_id=$1)`, services.IDFromPath(r, "id"), p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.Conflict("unit not found or still has child units"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) ListMemberships(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	rows, err := h.DB.Query(r.Context(), `SELECT m.id,m.user_id,u.name,u.employee_code,m.unit_id,ou.name,m.level_id,hl.name,m.is_primary,m.valid_from,m.valid_to
		FROM user_unit_memberships m JOIN users u ON u.id=m.user_id JOIN organization_units ou ON ou.id=m.unit_id LEFT JOIN hierarchy_levels hl ON hl.id=m.level_id
		WHERE m.workspace_id=client_workspace_id($1) ORDER BY ou.name,u.name`, p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, user, unit, level *uuid.UUID
		var userName, emp, unitName, levelName *string
		var primary bool
		var from, to any
		var membershipID uuid.UUID
		if err := rows.Scan(&membershipID, &user, &userName, &emp, &unit, &unitName, &level, &levelName, &primary, &from, &to); err != nil {
			services.Error(w, r, err)
			return
		}
		id = &membershipID
		out = append(out, map[string]any{"id": id, "user_id": user, "user_name": userName, "employee_code": emp, "unit_id": unit, "unit_name": unitName, "level_id": level, "level_name": levelName, "is_primary": primary, "valid_from": from, "valid_to": to})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out})
}
func (h *Handler) CreateMembership(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req struct {
		UserID    uuid.UUID  `json:"user_id"`
		UnitID    uuid.UUID  `json:"unit_id"`
		LevelID   *uuid.UUID `json:"level_id"`
		IsPrimary bool       `json:"is_primary"`
		ValidFrom *string    `json:"valid_from"`
		ValidTo   *string    `json:"valid_to"`
	}
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	var id uuid.UUID
	err := h.DB.QueryRow(r.Context(), `INSERT INTO user_unit_memberships(workspace_id,user_id,unit_id,level_id,is_primary,valid_from,valid_to)
		SELECT client_workspace_id($1),$2,$3,$4,$5,NULLIF($6,'')::date,NULLIF($7,'')::date
		WHERE EXISTS(SELECT 1 FROM users u WHERE u.id=$2 AND u.workspace_id=client_workspace_id($1))
		  AND EXISTS(SELECT 1 FROM organization_units ou WHERE ou.id=$3 AND ou.workspace_id=client_workspace_id($1))
		  AND ($4::uuid IS NULL OR EXISTS(SELECT 1 FROM hierarchy_levels hl WHERE hl.id=$4 AND hl.workspace_id=client_workspace_id($1))) RETURNING id`,
		p.OrgID, req.UserID, req.UnitID, req.LevelID, req.IsPrimary, req.ValidFrom, req.ValidTo).Scan(&id)
	if err != nil {
		services.Error(w, r, services.Conflict("membership already exists or contains an invalid reference"))
		return
	}
	services.JSON(w, http.StatusCreated, map[string]any{"id": id})
}
func (h *Handler) DeleteMembership(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM user_unit_memberships WHERE id=$1 AND workspace_id=client_workspace_id($2)`, services.IDFromPath(r, "id"), p.OrgID)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("membership not found"))
		return
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
