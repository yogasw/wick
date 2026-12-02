package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/tags"
	"github.com/yogasw/wick/pkg/tool"
)

// Sharing a workflow with a person, from the workflow list's ⋯ menu.
//
// A share is a holder of the workflow's "owner:<id>" tag, the same tag the
// workflow list reads (workflowsVisibleTo) and /admin/workflows grants by
// hand. So a person added here sees and edits the workflow like its owner,
// and an admin sees the same holders on the admin page: one mechanism, two
// doors. The creator (created_by) is a holder too but cannot be removed
// here; handing a workflow on is the admin owner picker's job.
//
// A share does not widen what the recipient may reach: saving still checks
// the EDITOR's own access to every project and pinned session a node names
// (repository.checkProjects / checkPinnedSessions).

func registerSPAWorkflowShares(r tool.Router) {
	r.GET("/api/workflows/shares/{id}", spaWorkflowShares)
	r.POST("/api/workflows/shares/{id}", spaWorkflowShareAdd)
	r.POST("/api/workflows/shares/{id}/{uid}/remove", spaWorkflowShareRemove)
}

// workflowShareRow is one person who holds the workflow.
type workflowShareRow struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Owner  bool   `json:"owner"`
}

// workflowCreator returns the workflow's created_by, or ok=false when no
// workflow has this id.
func workflowCreator(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	if w, err := globalWorkflowMgr.Service.Load(id); err == nil {
		return w.CreatedBy, true
	}
	if w, err := globalWorkflowMgr.Service.LoadDraft(id); err == nil {
		return w.CreatedBy, true
	}
	return "", false
}

// canManageWorkflowShares: the creator, a holder of the owner tag, or an
// admin. Same people who see the workflow in their list.
func canManageWorkflowShares(ctx context.Context, u *entity.User, id, creator string) bool {
	if u == nil {
		return false
	}
	if u.IsAdmin() || (creator != "" && creator == u.ID) {
		return true
	}
	if globalTagsSvc == nil {
		return false
	}
	ok, _ := globalTagsSvc.UserOwnsResource(ctx, u.ID, id)
	return ok
}

// loadSharedWorkflow resolves the path id and refuses a caller who may not
// manage its shares. Writes the error response itself.
func loadSharedWorkflow(c *tool.Ctx) (id, creator string, ok bool) {
	if notReadyWorkflow(c) {
		return "", "", false
	}
	if globalDB == nil || globalTagsSvc == nil {
		c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "sharing is not available on this install"})
		return "", "", false
	}
	id = c.PathValue("id")
	creator, found := workflowCreator(id)
	if !found {
		c.JSON(http.StatusNotFound, map[string]string{"error": "workflow not found"})
		return "", "", false
	}
	if !canManageWorkflowShares(c.Context(), login.GetUser(c.Context()), id, creator) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "only the workflow's owner, someone it is shared with, or an admin can change who has it"})
		return "", "", false
	}
	return id, creator, true
}

// workflowShareRows lists the holders of "owner:<id>", the creator first.
func workflowShareRows(id, creator string) ([]workflowShareRow, error) {
	var userIDs []string
	err := globalDB.Table("user_tags").
		Joins("JOIN tags ON tags.id = user_tags.tag_id").
		Where("tags.name = ?", "owner:"+id).
		Pluck("user_tags.user_id", &userIDs).Error
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(userIDs)+1)
	if creator != "" {
		ids = append(ids, creator)
		seen[creator] = true
	}
	for _, uid := range userIDs {
		if !seen[uid] {
			seen[uid] = true
			ids = append(ids, uid)
		}
	}
	rows := make([]workflowShareRow, 0, len(ids))
	if len(ids) == 0 {
		return rows, nil
	}
	var users []entity.User
	if err := globalDB.Select("id", "name", "email").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return nil, err
	}
	byID := make(map[string]entity.User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	for _, uid := range ids {
		u, found := byID[uid]
		if !found {
			continue // a holder whose account is gone
		}
		rows = append(rows, workflowShareRow{UserID: uid, Name: displayNameOf(u), Email: u.Email, Owner: uid == creator})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Owner != rows[j].Owner {
			return rows[i].Owner
		}
		return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name)
	})
	return rows, nil
}

func writeWorkflowShares(c *tool.Ctx, id, creator string) {
	rows, err := workflowShareRows(id, creator)
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": "could not load who has this workflow"})
		return
	}
	c.JSON(http.StatusOK, map[string]any{"shares": rows})
}

// spaWorkflowShares handles GET /api/workflows/shares/{id}.
func spaWorkflowShares(c *tool.Ctx) {
	id, creator, ok := loadSharedWorkflow(c)
	if !ok {
		return
	}
	writeWorkflowShares(c, id, creator)
}

// shareError is a refusal with the HTTP status the handler answers.
type shareError struct {
	status int
	msg    string
}

func (e *shareError) Error() string { return e.msg }

// shareWorkflowByEmail makes the approved wick account with this email a
// holder of "owner:<id>". The creator is linked too, so a workflow from
// before owner tags never leaves its creator outside their own list.
func shareWorkflowByEmail(ctx context.Context, db *gorm.DB, id, creator, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") {
		return &shareError{http.StatusBadRequest, "enter the person's email"}
	}
	var u entity.User
	err := db.WithContext(ctx).Select("id", "email", "approved").Where("LOWER(email) = ?", email).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &shareError{http.StatusNotFound, "no wick account uses " + email + "; they need to sign in to wick once first"}
	}
	if err != nil {
		return &shareError{http.StatusInternalServerError, "could not look up that email"}
	}
	if !u.Approved {
		return &shareError{http.StatusConflict, email + " has not been approved yet; an admin approves the account first"}
	}
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if creator != "" {
			if err := tags.SetOwnerTx(tx, id, "", "", creator, tags.OwnerAdd); err != nil {
				return err
			}
		}
		return tags.SetOwnerTx(tx, id, "", "", u.ID, tags.OwnerAdd)
	})
	if err != nil {
		return &shareError{http.StatusInternalServerError, "could not share: " + err.Error()}
	}
	return nil
}

// unshareWorkflow drops uid from "owner:<id>". The creator stays: moving a
// workflow to someone else is the admin owner picker's job.
func unshareWorkflow(ctx context.Context, db *gorm.DB, id, creator, uid string) error {
	if uid == "" || uid == creator {
		return &shareError{http.StatusConflict, "the owner keeps the workflow; an admin can hand it to someone else on /admin/workflows"}
	}
	var t entity.Tag
	err := db.WithContext(ctx).Where("name = ?", "owner:"+id).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err == nil {
		err = db.WithContext(ctx).Where("user_id = ? AND tag_id = ?", uid, t.ID).Delete(&entity.UserTag{}).Error
	}
	if err != nil {
		return &shareError{http.StatusInternalServerError, "could not remove: " + err.Error()}
	}
	return nil
}

func answerShareChange(c *tool.Ctx, id, creator string, err error) {
	var se *shareError
	if errors.As(err, &se) {
		c.JSON(se.status, map[string]string{"error": se.msg})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeWorkflowShares(c, id, creator)
}

// spaWorkflowShareAdd handles POST /api/workflows/shares/{id} with
// {"email": "..."}. Answers the updated list.
func spaWorkflowShareAdd(c *tool.Ctx) {
	id, creator, ok := loadSharedWorkflow(c)
	if !ok {
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(io.LimitReader(c.R.Body, 1<<16)).Decode(&body); err != nil {
		c.JSON(http.StatusBadRequest, map[string]string{"error": "send {\"email\": \"...\"}"})
		return
	}
	answerShareChange(c, id, creator, shareWorkflowByEmail(c.Context(), globalDB, id, creator, body.Email))
}

// spaWorkflowShareRemove handles POST /api/workflows/shares/{id}/{uid}/remove.
func spaWorkflowShareRemove(c *tool.Ctx) {
	id, creator, ok := loadSharedWorkflow(c)
	if !ok {
		return
	}
	answerShareChange(c, id, creator, unshareWorkflow(c.Context(), globalDB, id, creator, c.PathValue("uid")))
}

// WorkflowShares is the same sharing behind the Workflow connector's
// workflow_shares / workflow_share / workflow_unshare ops, so an agent can
// share a workflow for the person it works for. Every call is checked
// against callerID exactly like the ⋯ menu: the creator, a holder, or an
// admin.
type WorkflowShares struct{}

func (WorkflowShares) resolve(ctx context.Context, callerID, id string) (string, error) {
	if globalWorkflowMgr == nil || globalDB == nil || globalTagsSvc == nil {
		return "", errors.New("sharing is not available on this install")
	}
	creator, found := workflowCreator(id)
	if !found {
		return "", fmt.Errorf("no workflow with id %q", id)
	}
	if callerID == "" {
		return "", errors.New("sharing needs a person behind the call; this turn has none")
	}
	var u entity.User
	if err := globalDB.WithContext(ctx).Where("id = ?", callerID).First(&u).Error; err != nil {
		return "", errors.New("could not load the calling account")
	}
	if !canManageWorkflowShares(ctx, &u, id, creator) {
		return "", errors.New("only the workflow's owner, someone it is shared with, or an admin can change who has it")
	}
	return creator, nil
}

// List answers who has the workflow.
func (s WorkflowShares) List(ctx context.Context, callerID, id string) (any, error) {
	creator, err := s.resolve(ctx, callerID, id)
	if err != nil {
		return nil, err
	}
	rows, err := workflowShareRows(id, creator)
	if err != nil {
		return nil, err
	}
	return map[string]any{"workflow_id": id, "shares": rows}, nil
}

// Add shares the workflow with the approved account behind email.
func (s WorkflowShares) Add(ctx context.Context, callerID, id, email string) (any, error) {
	creator, err := s.resolve(ctx, callerID, id)
	if err != nil {
		return nil, err
	}
	if err := shareWorkflowByEmail(ctx, globalDB, id, creator, email); err != nil {
		return nil, err
	}
	return s.List(ctx, callerID, id)
}

// Remove takes the workflow away from who (a user id or an email).
func (s WorkflowShares) Remove(ctx context.Context, callerID, id, who string) (any, error) {
	creator, err := s.resolve(ctx, callerID, id)
	if err != nil {
		return nil, err
	}
	uid := strings.TrimSpace(who)
	if strings.Contains(uid, "@") {
		var u entity.User
		if err := globalDB.WithContext(ctx).Select("id").Where("LOWER(email) = ?", strings.ToLower(uid)).First(&u).Error; err != nil {
			return nil, fmt.Errorf("no wick account uses %s", uid)
		}
		uid = u.ID
	}
	if err := unshareWorkflow(ctx, globalDB, id, creator, uid); err != nil {
		return nil, err
	}
	return s.List(ctx, callerID, id)
}
