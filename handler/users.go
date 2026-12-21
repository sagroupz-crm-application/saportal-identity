// Package handler — users.go: user onboarding, bulk import, management.
package handler

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"identity/services"
)

// UserDTO is the API representation of a user.
type UserDTO struct {
	ID                 uuid.UUID        `json:"id"`
	OrgID              uuid.UUID        `json:"org_id"`
	Name               string           `json:"name"`
	FirstName          *string          `json:"first_name,omitempty"`
	LastName           *string          `json:"last_name,omitempty"`
	Username           *string          `json:"username,omitempty"`
	Email              string           `json:"email"`
	Phone              *string          `json:"phone,omitempty"`
	Mobile             *string          `json:"mobile,omitempty"`
	Role               services.Role    `json:"role"`
	RoleID             *uuid.UUID       `json:"role_id,omitempty"`
	RoleName           *string          `json:"role_name,omitempty"`
	Menus              []string         `json:"menus,omitempty"`
	ManagerID          *uuid.UUID       `json:"manager_id,omitempty"`
	Vehicle            *string          `json:"vehicle_type,omitempty"`
	HomeLat            *float64         `json:"home_lat,omitempty"`
	HomeLng            *float64         `json:"home_lng,omitempty"`
	EmployeeCode       *string          `json:"employee_code,omitempty"`
	DateOfBirth        *string          `json:"date_of_birth,omitempty"`
	DateOfJoining      *string          `json:"date_of_joining,omitempty"`
	ShiftKey           *string          `json:"shift_key,omitempty"`
	ProductMappings    []ProductMapping `json:"product_mappings,omitempty"`
	CustomFields       json.RawMessage  `json:"custom_fields,omitempty"`
	IsActive           bool             `json:"is_active"`
	MustChangePassword bool             `json:"must_change_password"`
	WorkspaceID        *uuid.UUID       `json:"workspace_id,omitempty"`
	WorkspaceCode      *string          `json:"workspace_code,omitempty"`
	WorkspaceName      *string          `json:"workspace_name,omitempty"`
}

// ProductMapping is one Product Master node (segment or vertical) mapped to
// a user via user_product_nodes.
type ProductMapping struct {
	NodeID uuid.UUID `json:"node_id"`
	Name   string    `json:"name"`
	Level  int       `json:"level"`
}

// displayName builds the legacy display name from first/last name parts.
func displayName(first, last *string, fallback string) string {
	name := strings.TrimSpace(strings.Join([]string{deref(first), deref(last)}, " "))
	if name == "" {
		return fallback
	}
	return name
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// derefDate renders a date pointer as a SQL arg string ("" when unset).
func derefDate(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// validDate accepts nil (untouched), "" (clear) or YYYY-MM-DD; anything else
// is rejected before it can reach the database.
func validDate(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		empty := ""
		return &empty
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return nil
	}
	return &v
}

// boolJSON renders a bool as a JSON literal for audit payloads.
func boolJSON(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// ListUsers returns workspace-scoped users with server-side filters and paging.
func (h *Handler) ListUsers(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	pg := services.ParsePage(r)
	q := r.URL.Query()
	orgFilter, roleFilter := q.Get("org_id"), q.Get("role")
	roleID, status, managerID := q.Get("role_id"), q.Get("status"), q.Get("manager_id")
	filters := `
		FROM users u
		JOIN organizations o ON o.id = u.org_id
		LEFT JOIN roles ro ON ro.id = u.role_id
		WHERE u.workspace_id = client_workspace_id($1)
		  AND org_in_subtree(u.org_id, $1)
		  AND ($4::text = '' OR org_in_subtree(u.org_id, NULLIF($4,'')::uuid))
		  AND ($2::text = '' OR u.role::text = $2)
		  AND ($3::text = '' OR u.name ILIKE '%' || $3 || '%'
		       OR u.email::text ILIKE '%' || $3 || '%'
		       OR u.username::text ILIKE '%' || $3 || '%'
		       OR u.employee_code ILIKE '%' || $3 || '%')
		  AND ($5::text = '' OR u.role_id = NULLIF($5,'')::uuid)
		  AND ($6::text = '' OR ($6 = 'active' AND u.is_active) OR ($6 = 'inactive' AND NOT u.is_active))
		  AND ($7::text = '' OR u.manager_id = NULLIF($7,'')::uuid)`
	args := []any{p.OrgID, roleFilter, q.Get("q"), orgFilter, roleID, status, managerID}
	var total int
	if err := h.DB.QueryRow(r.Context(), `SELECT count(*) `+filters, args...).Scan(&total); err != nil {
		services.Error(w, r, err)
		return
	}
	args = append(args, pg.Limit, pg.Offset)
	rows, err := h.DB.Query(r.Context(), `
		SELECT u.id, u.org_id, o.name, u.name, u.first_name, u.last_name, u.username::text,
		       u.email::text, u.phone, u.mobile, u.role, u.role_id, ro.name,
		       u.manager_id, u.vehicle::text, u.home_lat, u.home_lng, u.is_active,
		       u.employee_code, u.date_of_birth::text, u.date_of_joining::text,
		       u.shift_key, u.custom_fields, u.last_login_at, u.locked_until, u.must_change_password,
		       COALESCE((
		           SELECT json_agg(json_build_object('node_id', n.id, 'name', n.name, 'level', n.level)
		                            ORDER BY n.level, n.name)
		           FROM user_product_nodes upn
		           JOIN product_master n ON n.id = upn.node_id
		           WHERE upn.user_id = u.id
		       ), '[]'::json)`+filters+`
		ORDER BY o.name, u.name LIMIT $8 OFFSET $9`, args...)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var u UserDTO
		var orgName string
		var mappings json.RawMessage
		var lastLogin, lockedUntil *time.Time
		var mustChange bool
		if err := rows.Scan(&u.ID, &u.OrgID, &orgName, &u.Name, &u.FirstName, &u.LastName,
			&u.Username, &u.Email, &u.Phone, &u.Mobile, &u.Role, &u.RoleID, &u.RoleName,
			&u.ManagerID, &u.Vehicle, &u.HomeLat, &u.HomeLng, &u.IsActive,
			&u.EmployeeCode, &u.DateOfBirth, &u.DateOfJoining,
			&u.ShiftKey, &u.CustomFields, &lastLogin, &lockedUntil, &mustChange, &mappings); err != nil {
			services.Error(w, r, err)
			return
		}
		u.ProductMappings = []ProductMapping{}
		_ = json.Unmarshal(mappings, &u.ProductMappings)
		out = append(out, map[string]any{
			"id": u.ID, "org_id": u.OrgID, "org_name": orgName, "name": u.Name,
			"first_name": u.FirstName, "last_name": u.LastName, "username": u.Username,
			"email": u.Email, "phone": u.Phone, "mobile": u.Mobile,
			"role": u.Role, "role_id": u.RoleID, "role_name": u.RoleName,
			"manager_id": u.ManagerID, "vehicle_type": u.Vehicle,
			"home_lat": u.HomeLat, "home_lng": u.HomeLng, "is_active": u.IsActive,
			"employee_code": u.EmployeeCode, "shift_key": u.ShiftKey, "product_mappings": u.ProductMappings,
			"date_of_birth": u.DateOfBirth, "date_of_joining": u.DateOfJoining,
			"custom_fields": u.CustomFields, "last_login_at": lastLogin, "locked_until": lockedUntil,
			"must_change_password": mustChange,
		})
	}
	services.JSON(w, http.StatusOK, map[string]any{"data": out, "limit": pg.Limit, "offset": pg.Offset, "total": total})
}

type upsertUserRequest struct {
	FirstName    *string       `json:"first_name"`
	LastName     *string       `json:"last_name"`
	Username     *string       `json:"username"`
	Name         string        `json:"name"` // legacy: combined display name
	Email        string        `json:"email"`
	Phone        *string       `json:"phone"`
	Mobile       *string       `json:"mobile"`
	RoleID       *uuid.UUID    `json:"role_id"`
	Role         services.Role `json:"role"`   // legacy enum role
	OrgID        *uuid.UUID    `json:"org_id"` // super admin only: place user in any organization
	ManagerID    *uuid.UUID    `json:"manager_id"`
	EmployeeCode *string       `json:"employee_code"`
	ShiftKey     *string       `json:"shift_key"`
	// Celebration dates (YYYY-MM-DD); empty string clears, nil leaves untouched.
	DateOfBirth  *string       `json:"date_of_birth"`
	DateOfJoining *string      `json:"date_of_joining"`
	// ProductNodes maps the user to Product Master segments/verticals.
	// nil = leave mappings untouched; an (empty) array = replace them.
	ProductNodes       *[]uuid.UUID `json:"product_nodes"`
	Vehicle            *string      `json:"vehicle_type"`
	HomeLat            *float64     `json:"home_lat"`
	HomeLng            *float64     `json:"home_lng"`
	Password           string       `json:"password"`
	MustChangePassword *bool        `json:"must_change_password"`
	// Onboarding flags a new hire as provisional: they join as an employee,
	// complete self-onboarding, and HR validation activates TargetRole / RoleID.
	Onboarding              *bool        `json:"onboarding"`
	OnboardingDueAt         *string      `json:"onboarding_due_at"`
	OnboardingAssignedHRID  *uuid.UUID   `json:"onboarding_assigned_hr_id"`
	IsActive                *bool        `json:"is_active"`
	// CustomFields holds client-defined extension values (nil = untouched).
	CustomFields *map[string]any `json:"custom_fields"`
}

// resolveRole turns a role_id (preferred) or a legacy enum role into the
// (enum role, role_id) pair stored on the user.
func (h *Handler) resolveRole(r *http.Request, req *upsertUserRequest) (services.Role, *uuid.UUID, error) {
	p, _ := services.FromContext(r.Context())
	if req.RoleID != nil && *req.RoleID != uuid.Nil {
		var base services.Role
		err := h.DB.QueryRow(r.Context(),
			`SELECT base_role FROM roles WHERE id = $1 AND workspace_id = client_workspace_id($2)`, *req.RoleID, p.OrgID).Scan(&base)
		if err != nil {
			return "", nil, services.BadRequest("unknown role_id")
		}
		return base, req.RoleID, nil
	}
	if req.Role.Valid() {
		return req.Role, nil, nil
	}
	return "", nil, services.BadRequest("a valid role or role_id is required")
}

func conflictOn(err error) string {
	switch {
	case strings.Contains(err.Error(), "users_workspace_email_key"), strings.Contains(err.Error(), "users_email_key"), strings.Contains(err.Error(), "users_org_email_key"):
		return "a user with this email already exists in this workspace"
	case strings.Contains(err.Error(), "users_workspace_username_key"), strings.Contains(err.Error(), "users_username_key"):
		return "a user with this username already exists in this workspace"
	case strings.Contains(err.Error(), "users_workspace_employee_code_key"), strings.Contains(err.Error(), "users_employee_code_key"):
		return "this employee code is already in use"
	}
	return ""
}

// CreateUser onboards a single user. Users land in the caller's organization;
// a super admin may pass org_id to place the user in any organization.
func (h *Handler) CreateUser(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	var req upsertUserRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	name := displayName(req.FirstName, req.LastName, req.Name)
	if name == "" || req.Email == "" {
		services.Error(w, r, services.BadRequest("first name and email are required"))
		return
	}
	role, roleID, err := h.resolveRole(r, &req)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if role == services.RoleSuperAdmin {
		services.Error(w, r, services.BadRequest("super admin users cannot be created here"))
		return
	}
	orgID := p.OrgID
	if req.OrgID != nil && *req.OrgID != uuid.Nil {
		if *req.OrgID != orgID && p.Role != services.RoleSuperAdmin {
			services.Error(w, r, services.Forbidden("only super admin can place users in another internal division"))
			return
		}
		orgID = *req.OrgID
	}
	var validOrg bool
	if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM organizations
		WHERE id = $1 AND workspace_id = client_workspace_id($2) AND kind = 'internal')`, orgID, p.OrgID).Scan(&validOrg); err != nil || !validOrg {
		services.Error(w, r, services.BadRequest("org_id must reference an internal division in your workspace"))
		return
	}
	if req.ManagerID != nil {
		var validManager bool
		_ = h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM users
			WHERE id = $1 AND workspace_id = client_workspace_id($2) AND is_active)`, *req.ManagerID, p.OrgID).Scan(&validManager)
		if !validManager {
			services.Error(w, r, services.BadRequest("manager must be an active user in your workspace"))
			return
		}
	}
	if err := h.validateShiftAssignment(r, orgID, req.ShiftKey); err != nil {
		services.Error(w, r, err)
		return
	}
	if req.Password != "" {
		if err := h.PasswordPolicy.Validate(req.Password); err != nil {
			services.Error(w, r, services.BadRequest(err.Error()))
			return
		}
	}
	generatedPassword := req.Password == ""
	if generatedPassword {
		req.Password = randomPassword()
	}
	stored := normalizePassword(req.Password)
	hash, _ := bcrypt.GenerateFromPassword([]byte(stored), bcrypt.DefaultCost)
	mustChange := generatedPassword
	if req.MustChangePassword != nil {
		mustChange = *req.MustChangePassword
	}

	// Provisional onboarding hire: joins as an employee; HR validation later
	// promotes them to the selected role / custom role_id.
	targetRole := ""
	var targetRoleID *uuid.UUID
	joinRole := role
	activeRoleID := roleID
	onboardingStatus := "none"
	onboardingDueAt := ""
	var assignedHRID *uuid.UUID
	if req.Onboarding != nil && *req.Onboarding && role != services.RoleSuperAdmin {
		targetRole = string(role)
		targetRoleID = roleID
		joinRole = services.RoleEmployee
		activeRoleID = nil
		onboardingStatus = "pending"
		onboardingDueAt = derefDate(req.OnboardingDueAt)
		if onboardingDueAt == "" {
			onboardingDueAt = derefDate(req.DateOfJoining)
		}
		if onboardingDueAt == "" {
			onboardingDueAt = time.Now().AddDate(0, 0, 7).Format("2006-01-02")
		}
		if req.OnboardingAssignedHRID != nil {
			assignedHRID = req.OnboardingAssignedHRID
		} else {
			uid := p.UserID
			assignedHRID = &uid
		}
	}

	var id uuid.UUID
	err = h.DB.OrgTx(r.Context(), orgID, p.UserID, func(q services.Querier) error {
		// A blank employee code uses the configured series; without one, the
		// existing optional-code behavior remains unchanged.
		if req.EmployeeCode == nil || strings.TrimSpace(*req.EmployeeCode) == "" {
			var generated *string
			if err := q.QueryRow(r.Context(), `SELECT allocate_number_series($1,'employee_code','{}'::jsonb)`, orgID).Scan(&generated); err != nil {
				return err
			}
			if generated != nil {
				req.EmployeeCode = generated
			}
		}
		return q.QueryRow(r.Context(), `
			INSERT INTO users (workspace_id, org_id, name, first_name, last_name, username, email, phone, mobile,
			                   role, role_id, manager_id, employee_code, shift_key, vehicle, home_lat, home_lng, password_hash, custom_fields, must_change_password,
			                   date_of_birth, date_of_joining, onboarding_status, onboarding_role, onboarding_role_id, onboarding_due_at, onboarding_assigned_hr_id)
			VALUES (client_workspace_id($1),$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,COALESCE($18,'{}'::jsonb),$19,
			        NULLIF($20,'')::date, NULLIF($21,'')::date, $22, NULLIF($23,''), $24, NULLIF($25,'')::date, $26) RETURNING id`,
			orgID, name, req.FirstName, req.LastName, req.Username, req.Email, req.Phone, req.Mobile,
			joinRole, activeRoleID, req.ManagerID, req.EmployeeCode, req.ShiftKey, req.Vehicle, req.HomeLat, req.HomeLng, string(hash), req.CustomFields, mustChange,
			derefDate(req.DateOfBirth), derefDate(req.DateOfJoining), onboardingStatus, targetRole, targetRoleID, onboardingDueAt, assignedHRID).Scan(&id)
	})
	if err != nil {
		if msg := conflictOn(err); msg != "" {
			services.Error(w, r, services.Conflict(msg))
			return
		}
		services.Error(w, r, err)
		return
	}
	if req.ProductNodes != nil {
		if err := h.replaceProductNodes(r, id, orgID, *req.ProductNodes); err != nil {
			services.Error(w, r, err)
			return
		}
	}
	h.DB.Audit(r.Context(), orgID, p.UserID, "user", id, "create", "",
		`{"email":"`+req.Email+`","name":"`+name+`","role":"`+string(role)+`"}`)
	response := map[string]any{"id": id}
	if generatedPassword {
		response["temporary_password"] = req.Password
	}
	services.JSON(w, http.StatusCreated, response)
}

// UpdateUser edits profile fields, reassigns the role, or deactivates the
// user. Any user in the caller's organization subtree may be edited.
func (h *Handler) UpdateUser(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	id := services.IDFromPath(r, "id")
	var req upsertUserRequest
	if err := services.Decode(r, &req); err != nil {
		services.Error(w, r, err)
		return
	}
	// Resolve a new role assignment when one was supplied.
	var role services.Role
	var roleID *uuid.UUID
	if (req.RoleID != nil && *req.RoleID != uuid.Nil) || req.Role.Valid() {
		var err error
		role, roleID, err = h.resolveRole(r, &req)
		if err != nil {
			services.Error(w, r, err)
			return
		}
		if role == services.RoleSuperAdmin {
			services.Error(w, r, services.BadRequest("cannot assign the super admin role"))
			return
		}
	}
	var targetOrg uuid.UUID
	if err := h.DB.QueryRow(r.Context(), `SELECT org_id FROM users
		WHERE id=$1 AND workspace_id=client_workspace_id($2) AND org_in_subtree(org_id,$2)`, id, p.OrgID).Scan(&targetOrg); err != nil {
		services.Error(w, r, services.NotFound("user not found"))
		return
	}
	if req.IsActive != nil && !*req.IsActive {
		if id == p.UserID.String() {
			services.Error(w, r, services.BadRequest("you cannot deactivate your own account"))
			return
		}
		var lastSuperAdmin bool
		if err := h.DB.QueryRow(r.Context(), `
			SELECT EXISTS(SELECT 1 FROM users target
				WHERE target.id=$1 AND target.role='super_admin' AND target.is_active
				  AND target.workspace_id=client_workspace_id($2))
			 AND NOT EXISTS(SELECT 1 FROM users other
				WHERE other.id<>$1 AND other.role='super_admin' AND other.is_active
				  AND other.workspace_id=client_workspace_id($2))`, id, p.OrgID).Scan(&lastSuperAdmin); err != nil {
			services.Error(w, r, err)
			return
		}
		if lastSuperAdmin {
			services.Error(w, r, services.BadRequest("cannot deactivate the last active super admin"))
			return
		}
	}
	divisionChanged := req.OrgID != nil && *req.OrgID != uuid.Nil && *req.OrgID != targetOrg
	if divisionChanged {
		if p.Role != services.RoleSuperAdmin {
			services.Error(w, r, services.Forbidden("only super admin can move a user to another internal division"))
			return
		}
		var validDivision bool
		if err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM organizations
			WHERE id=$1 AND workspace_id=client_workspace_id($2) AND kind='internal')`, *req.OrgID, p.OrgID).Scan(&validDivision); err != nil || !validDivision {
			services.Error(w, r, services.BadRequest("org_id must reference an internal division in your workspace"))
			return
		}
		targetOrg = *req.OrgID
	}
	if err := h.validateShiftAssignment(r, targetOrg, req.ShiftKey); err != nil {
		services.Error(w, r, err)
		return
	}
	name := displayName(req.FirstName, req.LastName, req.Name)
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE users SET
		  name       = COALESCE(NULLIF($3,''), name),
		  first_name = COALESCE($4, first_name),
		  last_name  = COALESCE($5, last_name),
		  username   = COALESCE(NULLIF($6::text,'')::citext, username),
		  phone      = COALESCE($7, phone),
		  mobile     = COALESCE($8, mobile),
		  role       = COALESCE(NULLIF($9::text,'')::user_role, role),
		  role_id    = COALESCE($10, role_id),
		  manager_id = COALESCE($11, manager_id),
		  employee_code = COALESCE(NULLIF($16,''), employee_code),
		  vehicle    = COALESCE(NULLIF($12::text,'')::vehicle_type, vehicle),
		  home_lat   = COALESCE($13, home_lat),
		  home_lng   = COALESCE($14, home_lng),
		  is_active  = COALESCE($15, is_active),
		  custom_fields = COALESCE($17, custom_fields),
		  shift_key = CASE WHEN $18::text IS NULL THEN shift_key ELSE NULLIF($18::text,'') END,
		  date_of_birth = CASE WHEN $20::text IS NULL THEN date_of_birth ELSE NULLIF($20::text,'')::date END,
		  date_of_joining = CASE WHEN $21::text IS NULL THEN date_of_joining ELSE NULLIF($21::text,'')::date END,
		  org_id = $19,
		  updated_at = now()
		WHERE id = $1 AND org_in_subtree(org_id, $2)
		  AND workspace_id = client_workspace_id($2)
		  AND ($11::uuid IS NULL OR EXISTS(SELECT 1 FROM users manager
		      WHERE manager.id = $11::uuid AND manager.workspace_id = client_workspace_id($2)))`,
		id, p.OrgID, name, req.FirstName, req.LastName, req.Username, req.Phone, req.Mobile,
		role, roleID, req.ManagerID, req.Vehicle, req.HomeLat, req.HomeLng, req.IsActive, deref(req.EmployeeCode), req.CustomFields, req.ShiftKey, targetOrg,
		validDate(req.DateOfBirth), validDate(req.DateOfJoining))
	if err != nil {
		if msg := conflictOn(err); msg != "" {
			services.Error(w, r, services.Conflict(msg))
			return
		}
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("user not found"))
		return
	}
	if req.ProductNodes != nil {
		userUUID, err := uuid.Parse(id)
		if err != nil {
			services.Error(w, r, services.NotFound("user not found"))
			return
		}
		if err := h.replaceProductNodes(r, userUUID, targetOrg, *req.ProductNodes); err != nil {
			services.Error(w, r, err)
			return
		}
	}
	if uid, err := uuid.Parse(id); err == nil {
		h.DB.Audit(r.Context(), p.OrgID, p.UserID, "user", uid, "update", "",
			`{"name":"`+name+`","role_changed":`+boolJSON(req.RoleID != nil || req.Role.Valid())+`,"division_changed":`+boolJSON(divisionChanged)+`,"active_set":`+boolJSON(req.IsActive != nil)+`}`)
	}
	services.JSON(w, http.StatusOK, map[string]string{"status": "updated", "org_id": targetOrg.String()})
}

// replaceProductNodes validates and replaces a user's Product Master
// mappings. Nodes must be segments (level 1) or verticals (level 2) inside
// the user's organization subtree.
func (h *Handler) replaceProductNodes(r *http.Request, userID, orgID uuid.UUID, nodes []uuid.UUID) error {
	// Dedupe while keeping order.
	seen := map[uuid.UUID]bool{}
	uniq := make([]uuid.UUID, 0, len(nodes))
	for _, n := range nodes {
		if n == uuid.Nil || seen[n] {
			continue
		}
		seen[n] = true
		uniq = append(uniq, n)
	}
	if len(uniq) > 0 {
		var found int
		if err := h.DB.QueryRow(r.Context(), `
			SELECT count(*) FROM product_master
			WHERE id = ANY($1) AND level IN (1, 2) AND org_in_subtree(org_id, $2)`,
			uniq, orgID).Scan(&found); err != nil {
			return err
		}
		if found != len(uniq) {
			return services.BadRequest("mapping must reference segments/verticals of your organization")
		}
	}
	if _, err := h.DB.Exec(r.Context(),
		`DELETE FROM user_product_nodes WHERE user_id = $1`, userID); err != nil {
		return err
	}
	if len(uniq) == 0 {
		return nil
	}
	_, err := h.DB.Exec(r.Context(), `
		INSERT INTO user_product_nodes (user_id, node_id, org_id)
		SELECT $1, pm.id, pm.org_id FROM product_master pm WHERE pm.id = ANY($2)`,
		userID, uniq)
	return err
}

// BulkImport onboards users from a CSV:
// name,email,phone,role,manager_email,vehicle,home_lat,home_lng
func (h *Handler) BulkImport(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		services.Error(w, r, services.BadRequest("multipart form with a 'file' field is required"))
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		services.Error(w, r, services.BadRequest("file field missing"))
		return
	}
	defer f.Close()

	recs, err := csv.NewReader(f).ReadAll()
	if err != nil || len(recs) < 2 {
		services.Error(w, r, services.BadRequest("CSV must contain a header row and at least one record"))
		return
	}
	created, failed := 0, []map[string]any{}
	for i, rec := range recs[1:] {
		if len(rec) < 4 {
			failed = append(failed, map[string]any{"row": i + 2, "reason": "too few columns"})
			continue
		}
		name, email, phone, role := strings.TrimSpace(rec[0]), strings.TrimSpace(rec[1]), strings.TrimSpace(rec[2]), strings.TrimSpace(rec[3])
		if name == "" || email == "" || !services.Role(role).Valid() {
			failed = append(failed, map[string]any{"row": i + 2, "reason": "invalid name/email/role"})
			continue
		}
		pwd := randomPassword()
		hash, _ := bcrypt.GenerateFromPassword([]byte(sha256Hex(pwd)), bcrypt.DefaultCost)
		var vehicle any
		if len(rec) > 5 && rec[5] != "" {
			vehicle = rec[5]
		}
		_, err := h.DB.Exec(r.Context(), `
			INSERT INTO users (workspace_id, org_id, name, first_name, email, phone, role, role_id, vehicle, password_hash)
			VALUES (client_workspace_id($1),$1,$2,$2,$3,$4,$5,
			        (SELECT id FROM roles WHERE base_role = $5::user_role
			         AND workspace_id = client_workspace_id($1) LIMIT 1), $6, $7)`,
			p.OrgID, name, email, phone, role, vehicle, string(hash))
		if err != nil {
			reason := err.Error()
			if msg := conflictOn(err); msg != "" {
				reason = msg
			}
			failed = append(failed, map[string]any{"row": i + 2, "reason": reason})
			continue
		}
		created++
	}
	services.JSON(w, http.StatusOK, map[string]any{"created": created, "failed": failed})
}

// Invite creates the user (if needed) and queues an email invite.
func (h *Handler) Invite(w http.ResponseWriter, r *http.Request) {
	// v1: delegates to CreateUser semantics; the notification service
	// handles SMTP delivery.
	h.CreateUser(w, r)
}

// loadMenus returns the menu keys for a role_id (nil role → nil menus).
func loadMenus(r *http.Request, h *Handler, roleID *uuid.UUID) []string {
	if roleID == nil {
		return nil
	}
	var raw json.RawMessage
	if err := h.DB.QueryRow(r.Context(),
		`SELECT menus FROM roles WHERE id = $1`, *roleID).Scan(&raw); err != nil {
		return nil
	}
	menus := []string{}
	_ = json.Unmarshal(raw, &menus)
	return menus
}

func randomPassword() string {
	b := make([]byte, 15)
	if _, err := rand.Read(b); err != nil {
		panic("secure random source unavailable")
	}
	// Fixed character classes guarantee the baseline policy; randomness comes
	// exclusively from crypto/rand and the result is never logged.
	return "Sap!7" + base64.RawURLEncoding.EncodeToString(b)
}
