// Package handler — offer_letter.go: offer letter PDF generation for selected referrals.
// HR fills compensation details, the service renders a branded PDF, stores it in
// blob storage and links it to the referral. Regeneration overwrites the file.
package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jung-kurt/gofpdf"

	"identity/services"
)

type offerDetails struct {
	CTCAnnual            float64 `json:"ctc_annual"`
	JoiningDate          string  `json:"joining_date"`
	TargetOnboardingDate string  `json:"target_onboarding_date,omitempty"`
	Location             string  `json:"location"`
	Notes                string  `json:"notes"`
}

func parseFlexibleFloat(raw any) float64 {
	switch v := raw.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		clean := strings.ReplaceAll(strings.TrimSpace(v), ",", "")
		f, _ := strconv.ParseFloat(clean, 64)
		return f
	default:
		return 0
	}
}

// GenerateOfferLetter renders and stores the offer letter for a selected candidate.
func (h *Handler) GenerateOfferLetter(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("storage is not configured"))
		return
	}
	id := services.IDFromPath(r, "id")
	var rawReq struct {
		CTCAnnual            any    `json:"ctc_annual"`
		JoiningDate          string `json:"joining_date"`
		TargetOnboardingDate string `json:"target_onboarding_date"`
		Location             string `json:"location"`
		Notes                string `json:"notes"`
	}
	if err := services.Decode(r, &rawReq); err != nil {
		services.Error(w, r, err)
		return
	}
	req := offerDetails{
		CTCAnnual:            parseFlexibleFloat(rawReq.CTCAnnual),
		JoiningDate:          strings.TrimSpace(rawReq.JoiningDate),
		TargetOnboardingDate: strings.TrimSpace(rawReq.TargetOnboardingDate),
		Location:             strings.TrimSpace(rawReq.Location),
		Notes:                strings.TrimSpace(rawReq.Notes),
	}
	if req.CTCAnnual <= 0 {
		services.Error(w, r, services.BadRequest("annual CTC is required"))
		return
	}
	if req.JoiningDate == "" {
		services.Error(w, r, services.BadRequest("joining date is required"))
		return
	}
	if req.TargetOnboardingDate == "" {
		req.TargetOnboardingDate = req.JoiningDate
	}

	var rf referral
	row := h.DB.QueryRow(r.Context(), referralSelect+`
		WHERE fr.id = $1 AND fr.workspace_id = client_workspace_id($2)`, id, p.OrgID)
	var err error
	if rf, err = referralFrom(row); err != nil {
		services.Error(w, r, services.NotFound("referral not found"))
		return
	}
	if rf.Status != "selected" && rf.Status != "onboarded" {
		services.Error(w, r, services.BadRequest("offer letter can only be generated for a selected referral"))
		return
	}

	// Load requisition extras and company display name.
	var employmentType, location, jd, companyName, hrName string
	_ = h.DB.QueryRow(r.Context(), `
		SELECT r.employment_type, r.location, COALESCE(r.jd,''), COALESCE(o.name,''), COALESCE(u.name,'')
		FROM job_referrals fr
		JOIN job_requisitions r ON r.id = fr.requisition_id
		LEFT JOIN organizations o ON o.id = fr.workspace_id
		JOIN users u ON u.id = $2
		WHERE fr.id = $1`, id, p.UserID).Scan(&employmentType, &location, &jd, &companyName, &hrName)
	if strings.TrimSpace(req.Location) != "" {
		location = strings.TrimSpace(req.Location)
	}
	if companyName == "" {
		companyName = "SA Portal"
	}

	detailsJSON, _ := json.Marshal(req)
	key := fmt.Sprintf("offers/%s/offer-letter.pdf", rf.ID)
	pdfBytes, err := renderOfferLetter(offerLetterData{
		Company:      companyName,
		Candidate:    rf.CandidateName,
		JobTitle:     rf.JobTitle,
		Employment:   employmentType,
		Location:     location,
		JD:           jd,
		CTC:          req.CTCAnnual,
		JoiningDate:  req.JoiningDate,
		Notes:        req.Notes,
		HRName:       hrName,
		RefCode:      rf.ID.String()[:8],
		CandidateEmail: rf.CandidateEmail,
	})
	if err != nil {
		services.Error(w, r, fmt.Errorf("render offer letter: %w", err))
		return
	}
	if err := h.Blob.Upload(r.Context(), key, "application/pdf", bytes.NewReader(pdfBytes), int64(len(pdfBytes))); err != nil {
		services.Error(w, r, fmt.Errorf("store offer letter: %w", err))
		return
	}

	tag, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals
		SET offer_details = $2, offer_file_key = $3, offer_file_name = 'offer-letter.pdf',
		    offer_generated_at = now(), offer_generated_by = $4,
		    joining_date = NULLIF($6,'')::date,
		    target_onboarding_date = COALESCE(NULLIF($7,'')::date, NULLIF($6,'')::date),
		    stage_due_at = COALESCE(NULLIF($7,''), NULLIF($6,''))::timestamptz,
		    updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($5)`,
		id, string(detailsJSON), key, p.UserID, p.OrgID, req.JoiningDate, req.TargetOnboardingDate)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		services.Error(w, r, services.NotFound("referral not found"))
		return
	}

	// Issue a fresh single-use registration invite (rotates any previous one).
	inviteToken := uuid.New()
	if _, err := h.DB.Exec(r.Context(), `
		UPDATE job_referrals SET invite_token = $2, invite_expires_at = now() + $3::interval,
		       invite_used_at = NULL, updated_at = now()
		WHERE id = $1 AND workspace_id = client_workspace_id($4)`,
		id, inviteToken, fmt.Sprintf("%d seconds", int64(inviteValidity.Seconds())), p.OrgID); err != nil {
		services.Error(w, r, err)
		return
	}
	registrationURL := h.PublicBaseURL + "/register?token=" + inviteToken.String()

	if rf.ReferrerID != nil {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', $3, $4, '/referrals')`,
			p.OrgID, *rf.ReferrerID,
			"Offer letter generated for "+rf.CandidateName,
			fmt.Sprintf("The offer letter for your referral %s (%s) has been generated and sent to the candidate with a registration link.", rf.CandidateName, rf.JobTitle))
	}
	if rf.RecruiterID != nil && *rf.RecruiterID != p.UserID {
		_, _ = h.DB.Exec(r.Context(), `
			INSERT INTO notifications(org_id, user_id, kind, title, body, link)
			VALUES ($1, $2, 'approval', $3, $4, '/onboarding?review=1')`,
			p.OrgID, *rf.RecruiterID,
			"Offer issued — track onboarding timeline: "+rf.CandidateName,
			fmt.Sprintf("%s (%s) is scheduled to join on %s (Onboarding target: %s).", rf.CandidateName, rf.JobTitle, req.JoiningDate, req.TargetOnboardingDate))
	}

	download, _ := h.Blob.DownloadURL(r.Context(), key)

	// Best-effort email to the candidate with the offer PDF attached; the
	// request still succeeds when SMTP is down — the UI reports email_sent.
	emailSent := false
	if h.SMTP.Enabled() && rf.CandidateEmail != "" {
		body := fmt.Sprintf("Dear %s,\n\nPlease find attached your offer letter for the position of %s at %s.\n\nAnnual CTC: Rs.%.2f\nJoining Date: %s\nLocation: %s\n\nNext step — set up your account and complete onboarding registration (valid for 14 days):\n%s\n\nSign in with this email address (%s) and the password you choose.\n\nWarm regards,\n%s\nHuman Resources",
			rf.CandidateName, rf.JobTitle, companyName, req.CTCAnnual, req.JoiningDate, location, registrationURL, rf.CandidateEmail, hrName)
		if err := h.SMTP.Send(rf.CandidateEmail, fmt.Sprintf("Offer of Employment - %s - %s", rf.JobTitle, companyName), body,
			services.Attachment{Filename: services.FilenameForAttachment("offer-letter-" + rf.ID.String()[:8] + ".pdf"), ContentType: "application/pdf", Data: pdfBytes}); err == nil {
			emailSent = true
		} else {
			slog.Warn("offer letter email failed", "referral", rf.ID, "err", err)
		}
	}

	services.JSON(w, http.StatusOK, map[string]any{
		"offer_file_key":     key,
		"offer_file_name":    "offer-letter.pdf",
		"offer_generated_at": time.Now().UTC().Format(time.RFC3339),
		"offer_details":      req,
		"download_url":       download,
		"email_sent":         emailSent,
		"registration_url":   registrationURL,
	})
}

// GetOfferLetter returns a presigned download URL. Allowed for HR/admin or the referrer.
func (h *Handler) GetOfferLetter(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("storage is not configured"))
		return
	}
	id := services.IDFromPath(r, "id")
	var fileKey string
	var referrer *uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		SELECT COALESCE(offer_file_key,''), referrer_id FROM job_referrals
		WHERE id = $1 AND workspace_id = client_workspace_id($2)`, id, p.OrgID).Scan(&fileKey, &referrer)
	if err != nil || fileKey == "" {
		services.Error(w, r, services.NotFound("no offer letter for this referral"))
		return
	}
	hrRole := p.Role == services.RoleHRAdmin || p.Role == services.RoleSuperAdmin || p.Role == services.RoleMD
	if !hrRole && (referrer == nil || *referrer != p.UserID) {
		services.Error(w, r, services.Forbidden("only HR or the referrer can download the offer letter"))
		return
	}
	url, err := h.Blob.DownloadURL(r.Context(), fileKey)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"url": url, "file_name": "offer-letter.pdf"})
}

// ViewReferralResume returns a presigned URL for the referred candidate's resume.
// Allowed for HR roles or the referrer (mirrors ViewOnboardingDocument semantics).
func (h *Handler) ViewReferralResume(w http.ResponseWriter, r *http.Request) {
	p, _ := services.FromContext(r.Context())
	if h.Blob == nil {
		services.Error(w, r, services.BadRequest("storage is not configured"))
		return
	}
	id := services.IDFromPath(r, "id")
	var fileKey, fileName string
	var referrer *uuid.UUID
	err := h.DB.QueryRow(r.Context(), `
		SELECT COALESCE(resume_file_key,''), COALESCE(resume_file_name,''), referrer_id
		FROM job_referrals
		WHERE id = $1 AND workspace_id = client_workspace_id($2)`, id, p.OrgID).Scan(&fileKey, &fileName, &referrer)
	if err != nil || fileKey == "" {
		services.Error(w, r, services.NotFound("no resume attached to this referral"))
		return
	}
	hrRole := p.Role == services.RoleHRAdmin || p.Role == services.RoleSuperAdmin || p.Role == services.RoleMD || p.Role == services.RoleManager
	if !hrRole && (referrer == nil || *referrer != p.UserID) {
		services.Error(w, r, services.Forbidden("only HR or the referrer can view the resume"))
		return
	}
	url, err := h.Blob.DownloadURL(r.Context(), fileKey)
	if err != nil {
		services.Error(w, r, err)
		return
	}
	services.JSON(w, http.StatusOK, map[string]any{"url": url, "file_name": services.FilenameForAttachment(fileName)})
}

type offerLetterData struct {
	Company        string
	Candidate      string
	CandidateEmail string
	JobTitle       string
	Employment     string
	Location       string
	JD             string
	CTC            float64
	JoiningDate    string
	Notes          string
	HRName         string
	RefCode        string
}

func renderOfferLetter(d offerLetterData) ([]byte, error) {
	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := pdf.UnicodeTranslatorFromDescriptor("cp1252")
	norm := strings.NewReplacer(
		"\u2014", "-", "\u2013", "-", // em/en dash
		"\u2018", "'", "\u2019", "'", // smart single quotes
		"\u201c", `"`, "\u201d", `"`, // smart double quotes
		"\u20b9", "Rs.", // rupee sign
	)
	T := func(s string) string { return tr(norm.Replace(s)) }
	pdf.SetMargins(18, 18, 18)
	pdf.AddPage()

	// Header band
	pdf.SetFillColor(30, 41, 59)
	pdf.Rect(0, 0, 210, 28, "F")
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Arial", "B", 16)
	pdf.SetXY(18, 9)
	pdf.Cell(0, 8, T(d.Company))
	pdf.SetFont("Arial", "", 9)
	pdf.SetXY(18, 18)
	pdf.Cell(0, 5, T("Offer of Employment"))
	pdf.SetXY(140, 12)
	pdf.Cell(0, 5, T("Ref: OFF-"+strings.ToUpper(d.RefCode)))
	pdf.SetXY(140, 18)
	pdf.Cell(0, 5, T(time.Now().Format("02 Jan 2006")))

	pdf.SetTextColor(30, 41, 59)
	pdf.SetFont("Arial", "", 10)
	pdf.SetY(36)
	pdf.MultiCell(0, 5, T("Date: "+time.Now().Format("02 January 2006")), "", "L", false)
	pdf.MultiCell(0, 5, T("To,\n"+d.Candidate+(func() string {
		if d.CandidateEmail != "" {
			return "  <" + d.CandidateEmail + ">"
		}
		return ""
	})()), "", "L", false)

	pdf.SetFont("Arial", "B", 11)
	pdf.MultiCell(0, 5, T("\nSubject: Offer of Employment - "+d.JobTitle), "", "L", false)

	employment := strings.ReplaceAll(d.Employment, "_", " ")
	pdf.SetFont("Arial", "", 10)
	pdf.MultiCell(0, 5, T("Dear "+d.Candidate+",\n\nWe are pleased to offer you the position of "+d.JobTitle+
		" on a "+employment+" basis at our "+d.Location+" location, subject to the terms below."), "", "J", false)

	pdf.SetFont("Arial", "B", 10)
	pdf.MultiCell(0, 5, T("\nPosition Details"), "", "L", false)
	pdf.SetFont("Arial", "", 10)
	pdf.MultiCell(0, 5, T("Designation:  "+d.JobTitle+
		"\nEmployment Type:  "+employment+
		"\nWork Location:  "+d.Location+
		"\nAnnual CTC:  Rs."+fmt.Sprintf("%.2f", d.CTC)+
		"\nJoining Date:  "+d.JoiningDate), "", "L", false)

	if strings.TrimSpace(d.JD) != "" {
		pdf.SetFont("Arial", "B", 10)
		pdf.MultiCell(0, 5, T("\nRole Summary"), "", "L", false)
		pdf.SetFont("Arial", "", 10)
		pdf.MultiCell(0, 5, T(strings.TrimSpace(d.JD)), "", "J", false)
	}
	if strings.TrimSpace(d.Notes) != "" {
		pdf.SetFont("Arial", "B", 10)
		pdf.MultiCell(0, 5, T("\nAdditional Terms"), "", "L", false)
		pdf.SetFont("Arial", "", 10)
		pdf.MultiCell(0, 5, T(strings.TrimSpace(d.Notes)), "", "J", false)
	}

	pdf.MultiCell(0, 5, T("\nThis offer is contingent upon successful completion of background verification and "+
		"onboarding formalities through the SA Portal onboarding flow. Please confirm your acceptance by the joining date."), "", "J", false)

	pdf.SetFont("Arial", "B", 10)
	pdf.MultiCell(0, 5, T("\n\nFor "+d.Company), "", "L", false)
	pdf.SetFont("Arial", "", 10)
	pdf.MultiCell(0, 5, T("\n________________________\n"+d.HRName+"\nHuman Resources"), "", "L", false)

	pdf.SetFont("Arial", "I", 8)
	pdf.SetTextColor(100, 116, 139)
	pdf.SetY(280)
	pdf.MultiCell(0, 4, T("Generated by SA Portal on "+time.Now().Format("02 Jan 2006 15:04")+" | Ref OFF-"+strings.ToUpper(d.RefCode)), "", "C", false)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
