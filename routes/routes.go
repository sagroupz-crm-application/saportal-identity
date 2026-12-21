// Package routes — routes.go: identity service endpoint registrations.
package routes

import (
	"net/http"

	"identity/handler"
	"identity/services"
)

// New builds the HTTP mux with all identity routes wired.
func New(h *handler.Handler, jwtm *services.Manager) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", Health("identity"))
	mux.HandleFunc("GET /openapi.yaml", OpenAPI)

	// Public auth endpoints. MFA challenges are single-purpose and expire in 5m.
	mux.HandleFunc("POST /api/v1/auth/login", h.Login)
	mux.HandleFunc("POST /api/v1/auth/mfa/verify", h.MFAVerify)
	mux.HandleFunc("POST /api/v1/auth/refresh", h.Refresh)
	mux.Handle("POST /api/v1/auth/forgot-password", RateLimit(3, 10)(http.HandlerFunc(h.ForgotPassword)))
	mux.Handle("POST /api/v1/auth/reset-password", RateLimit(5, 10)(http.HandlerFunc(h.ResetPassword)))
	mux.HandleFunc("GET /api/v1/auth/signin-config", h.SSOConfig)
	mux.Handle("GET /api/v1/auth/sso/{provider}", RateLimit(10, 10)(http.HandlerFunc(h.SSOStart)))
	mux.HandleFunc("GET /api/v1/auth/sso/{provider}/callback", h.SSOCallback)

	// Public candidate registration (single-use invite token from the offer email).
	mux.HandleFunc("GET /api/v1/candidates/register", h.GetCandidateRegistration)
	mux.HandleFunc("POST /api/v1/candidates/register", h.CompleteCandidateRegistration)

	// Authenticated
	authed := Authn(jwtm)
	mux.Handle("POST /api/v1/auth/logout", authed(http.HandlerFunc(h.Logout)))
	mux.Handle("POST /api/v1/auth/change-password", authed(RateLimit(1, 5)(http.HandlerFunc(h.ChangePassword))))
	mux.Handle("GET /api/v1/auth/mfa", authed(http.HandlerFunc(h.MFAStatus)))
	mux.Handle("POST /api/v1/auth/mfa/setup", authed(http.HandlerFunc(h.MFASetup)))
	mux.Handle("POST /api/v1/auth/mfa/enable", authed(http.HandlerFunc(h.MFAEnable)))
	mux.Handle("POST /api/v1/auth/mfa/disable", authed(http.HandlerFunc(h.MFADisable)))

	mux.Handle("GET /api/v1/users", authed(RequirePermission(h.DB, "users.view")(http.HandlerFunc(h.ListUsers))))
	mux.Handle("GET /api/v1/users/options", authed(http.HandlerFunc(h.ListWorkflowUsers)))
	mux.Handle("GET /api/v1/users/uniqueness", authed(RateLimit(2, 10)(RequirePermission(h.DB, "users.view")(http.HandlerFunc(h.CheckUserUnique)))))
	mux.Handle("POST /api/v1/users", authed(RequirePermission(h.DB, "users.create")(http.HandlerFunc(h.CreateUser))))
	mux.Handle("PATCH /api/v1/users/{id}", authed(RequirePermission(h.DB, "users.edit")(http.HandlerFunc(h.UpdateUser))))
	mux.Handle("POST /api/v1/users/{id}/reset-password", authed(RequirePermission(h.DB, "users.edit")(http.HandlerFunc(h.ResetUserPassword))))
	mux.Handle("POST /api/v1/users/{id}/unlock", authed(RequirePermission(h.DB, "users.edit")(http.HandlerFunc(h.UnlockUser))))
	mux.Handle("POST /api/v1/users/bulk-import", authed(RequirePermission(h.DB, "users.create")(http.HandlerFunc(h.BulkImport))))
	mux.Handle("POST /api/v1/users/invite", authed(RequirePermission(h.DB, "users.create")(http.HandlerFunc(h.Invite))))

	// Customer-only lists are also used by assigned field staff on mobile.
	// Internal/mixed organization lists retain the division-view permission;
	// Create/Update enforce internal_divisions.* for kind=internal and allow
	// sales/management roles for kind=customer & customer locations.
	mux.Handle("GET /api/v1/organizations", authed(http.HandlerFunc(h.ListOrganizations)))
	mux.Handle("POST /api/v1/organizations", authed(http.HandlerFunc(h.CreateOrganization)))
	mux.Handle("PATCH /api/v1/organizations/{id}", authed(http.HandlerFunc(h.UpdateOrganization)))
	mux.Handle("GET /api/v1/organizations/{id}/locations", authed(http.HandlerFunc(h.ListCustomerLocations)))
	mux.Handle("POST /api/v1/organizations/{id}/locations", authed(http.HandlerFunc(h.CreateCustomerLocation)))
	mux.Handle("PATCH /api/v1/customer-locations/{id}", authed(http.HandlerFunc(h.UpdateCustomerLocation)))
	mux.Handle("GET /api/v1/organizations/{id}/contacts", authed(http.HandlerFunc(h.ListCustomerContacts)))
	mux.Handle("POST /api/v1/organizations/{id}/contacts", authed(http.HandlerFunc(h.CreateCustomerContact)))
	mux.Handle("PATCH /api/v1/customer-contacts/{id}", authed(http.HandlerFunc(h.UpdateCustomerContact)))
	mux.Handle("DELETE /api/v1/customer-contacts/{id}", authed(http.HandlerFunc(h.DeleteCustomerContact)))

	mux.Handle("GET /api/v1/roles", authed(RequirePermission(h.DB, "roles.view")(http.HandlerFunc(h.ListRoles))))
	mux.Handle("GET /api/v1/permissions", authed(RequirePermission(h.DB, "roles.view")(http.HandlerFunc(h.ListPermissions))))
	mux.Handle("POST /api/v1/roles", authed(RequirePermission(h.DB, "roles.create")(http.HandlerFunc(h.CreateRole))))
	mux.Handle("PATCH /api/v1/roles/{id}", authed(RequirePermission(h.DB, "roles.edit")(http.HandlerFunc(h.UpdateRole))))
	mux.Handle("DELETE /api/v1/roles/{id}", authed(RequirePermission(h.DB, "roles.delete")(http.HandlerFunc(h.DeleteRole))))

	mux.Handle("GET /api/v1/stage-master", authed(RequirePermission(h.DB, "stages.view")(http.HandlerFunc(h.ListStageMaster))))
	mux.Handle("POST /api/v1/stage-master", authed(RequirePermission(h.DB, "stages.create")(http.HandlerFunc(h.CreateStageMaster))))
	mux.Handle("PUT /api/v1/stage-master/reorder", authed(RequirePermission(h.DB, "stages.edit")(http.HandlerFunc(h.ReorderStages))))
	mux.Handle("PATCH /api/v1/stage-master/{id}", authed(RequirePermission(h.DB, "stages.edit")(http.HandlerFunc(h.UpdateStageMaster))))
	mux.Handle("DELETE /api/v1/stage-master/{id}", authed(RequirePermission(h.DB, "stages.delete")(http.HandlerFunc(h.DeleteStageMaster))))

	mux.Handle("GET /api/v1/expense-rates", authed(RequirePermission(h.DB, "expense_rates.view")(http.HandlerFunc(h.ListRates))))
	mux.Handle("POST /api/v1/expense-rates", authed(RequirePermission(h.DB, "expense_rates.create")(http.HandlerFunc(h.SetRate))))
	mux.Handle("PATCH /api/v1/expense-rates/{id}", authed(RequirePermission(h.DB, "expense_rates.edit")(http.HandlerFunc(h.UpdateRate))))
	mux.Handle("DELETE /api/v1/expense-rates/{id}", authed(RequirePermission(h.DB, "expense_rates.delete")(http.HandlerFunc(h.DeleteRate))))

	mux.Handle("GET /api/v1/audit-logs", authed(RequirePermission(h.DB, "audit_logs.view")(http.HandlerFunc(h.ListAudit))))
	mux.Handle("POST /api/v1/audit-logs/{id}/undo", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.UndoAudit))))

	mux.Handle("GET /api/v1/settings", authed(RequirePermission(h.DB, "settings.view")(http.HandlerFunc(h.GetSettings))))
	mux.Handle("PUT /api/v1/settings", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.PutSettings))))
	mux.Handle("GET /api/v1/admin/labels", authed(RequirePermission(h.DB, "labels.view")(http.HandlerFunc(h.GetLabels))))
	mux.Handle("PUT /api/v1/admin/labels", authed(RequirePermission(h.DB, "labels.edit")(http.HandlerFunc(h.PutLabels))))
	mux.Handle("GET /api/v1/number-series", authed(RequirePermission(h.DB, "settings.view")(http.HandlerFunc(h.ListNumberSeries))))
	mux.Handle("PUT /api/v1/number-series/{document_type}", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.PutNumberSeries))))
	mux.Handle("GET /api/v1/crm-config", authed(http.HandlerFunc(h.GetCRMConfig)))
	mux.Handle("GET /api/v1/crm-picklists", authed(http.HandlerFunc(h.ListCRMPicklists)))
	mux.Handle("POST /api/v1/crm-picklists", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.CreateCRMPicklist))))
	mux.Handle("PATCH /api/v1/crm-picklists/{id}", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.UpdateCRMPicklist))))
	mux.Handle("DELETE /api/v1/crm-picklists/{id}", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.DeleteCRMPicklist))))

	// Employee self-onboarding: wizard config, document upload, submission and
	// HR review. Config edit and review are admin-tier; the rest any user can do.
	hrReview := RequireRole(services.RoleHRAdmin, services.RoleMD)
	mux.Handle("GET /api/v1/onboarding/config", authed(http.HandlerFunc(h.GetOnboardingConfig)))
	mux.Handle("PUT /api/v1/onboarding/config", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.PutOnboardingConfig))))
	mux.Handle("GET /api/v1/onboarding/mine", authed(http.HandlerFunc(h.GetMyOnboarding)))
	mux.Handle("PUT /api/v1/onboarding/draft", authed(http.HandlerFunc(h.SaveOnboardingDraft)))
	mux.Handle("POST /api/v1/onboarding/documents/sign", authed(http.HandlerFunc(h.SignOnboardingDocument)))
	mux.Handle("POST /api/v1/onboarding/documents/view", authed(http.HandlerFunc(h.ViewOnboardingDocument)))
	mux.Handle("POST /api/v1/onboarding/submit", authed(http.HandlerFunc(h.SubmitOnboarding)))
	mux.Handle("GET /api/v1/onboarding/review", authed(hrReview(http.HandlerFunc(h.ListOnboardingReview))))
	mux.Handle("GET /api/v1/onboarding/timeline", authed(hrReview(http.HandlerFunc(h.ListOnboardingTimeline))))
	mux.Handle("POST /api/v1/onboarding/review/{user_id}/decision", authed(hrReview(http.HandlerFunc(h.DecideOnboarding))))

	// Recruitment: requisitions (manager/HR/MD → MD approve → HR Recruiter assign & publish) and candidate pipeline.
	managerPlus := RequireRole(services.RoleHRAdmin, services.RoleMD, services.RoleManager, services.RoleLead)
	mux.Handle("GET /api/v1/recruiters", authed(http.HandlerFunc(h.ListRecruiters)))
	mux.Handle("POST /api/v1/requisitions", authed(managerPlus(http.HandlerFunc(h.CreateRequisition))))
	mux.Handle("GET /api/v1/requisitions", authed(http.HandlerFunc(h.ListRequisitions)))
	mux.Handle("POST /api/v1/requisitions/{id}/decision", authed(RequireRole(services.RoleMD)(http.HandlerFunc(h.DecideRequisition))))
	mux.Handle("PATCH /api/v1/requisitions/{id}", authed(hrReview(http.HandlerFunc(h.UpdateRequisition))))
	mux.Handle("GET /api/v1/job-openings", authed(http.HandlerFunc(h.ListJobOpenings)))
	mux.Handle("POST /api/v1/referrals/resume-sign", authed(http.HandlerFunc(h.SignReferralResume)))
	mux.Handle("POST /api/v1/referrals", authed(http.HandlerFunc(h.CreateReferral)))
	mux.Handle("GET /api/v1/referrals", authed(http.HandlerFunc(h.ListReferrals)))
	mux.Handle("PATCH /api/v1/referrals/{id}/status", authed(hrReview(http.HandlerFunc(h.UpdateReferralStatus))))
	mux.Handle("POST /api/v1/referrals/{id}/bonus-paid", authed(RequireRole(services.RoleHRAdmin)(http.HandlerFunc(h.MarkReferralBonusPaid))))
	mux.Handle("POST /api/v1/referrals/{id}/offer-letter", authed(hrReview(http.HandlerFunc(h.GenerateOfferLetter))))
	mux.Handle("GET /api/v1/referrals/{id}/offer-letter", authed(http.HandlerFunc(h.GetOfferLetter)))
	mux.Handle("POST /api/v1/referrals/{id}/resume-view", authed(http.HandlerFunc(h.ViewReferralResume)))
	mux.Handle("POST /api/v1/referrals/{id}/invite-link", authed(hrReview(http.HandlerFunc(h.ReferralInviteLink))))
	mux.Handle("GET /api/v1/referral-policy", authed(http.HandlerFunc(h.GetReferralPolicy)))
	mux.Handle("PUT /api/v1/referral-policy", authed(RequirePermission(h.DB, "settings.edit")(http.HandlerFunc(h.PutReferralPolicy))))

	mux.Handle("GET /api/v1/custom-fields", authed(RequirePermission(h.DB, "custom_fields.view")(http.HandlerFunc(h.ListFieldDefinitions))))
	mux.Handle("POST /api/v1/custom-fields", authed(RequirePermission(h.DB, "custom_fields.create")(http.HandlerFunc(h.CreateFieldDefinition))))
	mux.Handle("PATCH /api/v1/custom-fields/{id}", authed(RequirePermission(h.DB, "custom_fields.edit")(http.HandlerFunc(h.PatchFieldDefinition))))
	mux.Handle("DELETE /api/v1/custom-fields/{id}", authed(RequirePermission(h.DB, "custom_fields.delete")(http.HandlerFunc(h.DeleteFieldDefinition))))

	mux.Handle("GET /api/v1/workflow-rules", authed(RequirePermission(h.DB, "workflows.view")(http.HandlerFunc(h.ListWorkflowRules))))
	mux.Handle("POST /api/v1/workflow-rules", authed(RequirePermission(h.DB, "workflows.create")(http.HandlerFunc(h.CreateWorkflowRule))))
	mux.Handle("PATCH /api/v1/workflow-rules/{id}", authed(RequirePermission(h.DB, "workflows.edit")(http.HandlerFunc(h.PatchWorkflowRule))))
	mux.Handle("DELETE /api/v1/workflow-rules/{id}", authed(RequirePermission(h.DB, "workflows.delete")(http.HandlerFunc(h.DeleteWorkflowRule))))

	mux.Handle("GET /api/v1/workflow-subjects", authed(http.HandlerFunc(h.ListWorkflowSubjects)))
	mux.Handle("GET /api/v1/admin/workflows/definitions", authed(RequirePermission(h.DB, "workflows.view")(http.HandlerFunc(h.ListWorkflowDefinitions))))
	mux.Handle("POST /api/v1/admin/workflows/definitions", authed(RequirePermission(h.DB, "workflows.create")(http.HandlerFunc(h.CreateWorkflowDefinition))))
	mux.Handle("PUT /api/v1/admin/workflows/definitions/{id}", authed(RequirePermission(h.DB, "workflows.edit")(http.HandlerFunc(h.PutWorkflowDefinition))))
	mux.Handle("DELETE /api/v1/admin/workflows/definitions/{id}", authed(RequirePermission(h.DB, "workflows.delete")(http.HandlerFunc(h.DeleteWorkflowDefinition))))
	mux.Handle("POST /api/v1/admin/workflows/definitions/{id}/activate", authed(RequirePermission(h.DB, "workflows.edit")(http.HandlerFunc(h.ActivateWorkflowDefinition))))
	mux.Handle("POST /api/v1/admin/workflows/definitions/{id}/simulate", authed(RateLimit(1, 5)(RequirePermission(h.DB, "workflows.view")(http.HandlerFunc(h.SimulateWorkflowDefinition)))))
	mux.Handle("POST /api/v1/workflows/instances", authed(http.HandlerFunc(h.StartWorkflowInstance)))
	mux.Handle("GET /api/v1/workflows/tasks/my", authed(http.HandlerFunc(h.MyWorkflowTasks)))
	mux.Handle("GET /api/v1/workflows/instances/my", authed(http.HandlerFunc(h.MyWorkflowInstances)))
	mux.Handle("POST /api/v1/workflows/tasks/{id}/decision", authed(http.HandlerFunc(h.DecideWorkflowTask)))
	mux.Handle("POST /api/v1/workflows/instances/{id}/withdraw", authed(http.HandlerFunc(h.WithdrawWorkflowInstance)))
	mux.Handle("POST /api/v1/workflows/instances/{id}/resubmit", authed(http.HandlerFunc(h.ResubmitWorkflowInstance)))
	mux.Handle("GET /api/v1/workflows/instances/{id}/history", authed(http.HandlerFunc(h.WorkflowInstanceHistory)))
	mux.Handle("GET /api/v1/approval-delegations", authed(http.HandlerFunc(h.ListApprovalDelegations)))
	mux.Handle("POST /api/v1/approval-delegations", authed(http.HandlerFunc(h.CreateApprovalDelegation)))
	mux.Handle("PATCH /api/v1/approval-delegations/{id}", authed(http.HandlerFunc(h.UpdateApprovalDelegation)))

	mux.Handle("GET /api/v1/automation-events", authed(RequirePermission(h.DB, "automations.view")(http.HandlerFunc(h.ListAutomationEvents))))
	mux.Handle("GET /api/v1/admin/automations/rules", authed(RequirePermission(h.DB, "automations.view")(http.HandlerFunc(h.ListAutomationRules))))
	mux.Handle("POST /api/v1/admin/automations/rules", authed(RequirePermission(h.DB, "automations.create")(http.HandlerFunc(h.CreateAutomationRule))))
	mux.Handle("PUT /api/v1/admin/automations/rules/{id}", authed(RequirePermission(h.DB, "automations.edit")(http.HandlerFunc(h.PutAutomationRule))))
	mux.Handle("PATCH /api/v1/admin/automations/rules/{id}", authed(RequirePermission(h.DB, "automations.edit")(http.HandlerFunc(h.PatchAutomationRule))))
	mux.Handle("GET /api/v1/admin/automations/rules/{id}/runs", authed(RequirePermission(h.DB, "automations.view")(http.HandlerFunc(h.ListAutomationRuns))))

	mux.Handle("GET /api/v1/workspace", authed(RequirePermission(h.DB, "workspace.view")(http.HandlerFunc(h.GetWorkspace))))
	mux.Handle("PATCH /api/v1/workspace", authed(RequirePermission(h.DB, "workspace.edit")(http.HandlerFunc(h.UpdateWorkspace))))
	// Platform workspace onboarding remains restricted to the platform Super Admin.
	mux.Handle("GET /api/v1/workspaces", authed(RequireRole(services.RoleSuperAdmin)(http.HandlerFunc(h.ListWorkspaces))))
	mux.Handle("POST /api/v1/workspaces", authed(RequireRole(services.RoleSuperAdmin)(http.HandlerFunc(h.CreateWorkspace))))
	mux.Handle("GET /api/v1/hierarchy/levels", authed(RequirePermission(h.DB, "hierarchy.view")(http.HandlerFunc(h.ListHierarchyLevels))))
	mux.Handle("POST /api/v1/hierarchy/levels", authed(RequirePermission(h.DB, "hierarchy.create")(http.HandlerFunc(h.CreateHierarchyLevel))))
	mux.Handle("PATCH /api/v1/hierarchy/levels/{id}", authed(RequirePermission(h.DB, "hierarchy.edit")(http.HandlerFunc(h.UpdateHierarchyLevel))))
	mux.Handle("DELETE /api/v1/hierarchy/levels/{id}", authed(RequirePermission(h.DB, "hierarchy.delete")(http.HandlerFunc(h.DeleteHierarchyLevel))))
	mux.Handle("GET /api/v1/hierarchy/units", authed(RequirePermission(h.DB, "hierarchy.view")(http.HandlerFunc(h.ListUnits))))
	mux.Handle("POST /api/v1/hierarchy/units", authed(RequirePermission(h.DB, "hierarchy.create")(http.HandlerFunc(h.CreateUnit))))
	mux.Handle("PATCH /api/v1/hierarchy/units/{id}", authed(RequirePermission(h.DB, "hierarchy.edit")(http.HandlerFunc(h.UpdateUnit))))
	mux.Handle("PUT /api/v1/hierarchy/units/{id}/parent", authed(RequirePermission(h.DB, "hierarchy.edit")(http.HandlerFunc(h.MoveUnit))))
	mux.Handle("DELETE /api/v1/hierarchy/units/{id}", authed(RequirePermission(h.DB, "hierarchy.delete")(http.HandlerFunc(h.DeleteUnit))))
	mux.Handle("GET /api/v1/hierarchy/memberships", authed(RequirePermission(h.DB, "hierarchy.view")(http.HandlerFunc(h.ListMemberships))))
	mux.Handle("POST /api/v1/hierarchy/memberships", authed(RequirePermission(h.DB, "hierarchy.create")(http.HandlerFunc(h.CreateMembership))))
	mux.Handle("DELETE /api/v1/hierarchy/memberships/{id}", authed(RequirePermission(h.DB, "hierarchy.delete")(http.HandlerFunc(h.DeleteMembership))))

	return Chain(mux, Logger, CORS, ClientIP)
}
