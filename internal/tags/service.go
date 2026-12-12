package tags

import (
	"context"
	"errors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/tool"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

type Service struct {
	repo *repo

	// boot is a read-through snapshot used only while the process boots
	// (see EndBoot). Boot seeds default tags for every tool and connector
	// instance; against a remote Postgres the per-tag lookups added up to
	// many seconds. Nil outside boot, so live admin edits are always read
	// fresh from the DB.
	bootMu sync.Mutex
	boot   *bootSnap
}

type bootSnap struct {
	byName    map[string]*entity.Tag
	withLinks map[string]bool
}

// bootSnapshot returns the boot snapshot, loading it on first use.
// Nil when boot has ended or the load failed (callers fall back to DB).
func (s *Service) bootSnapshot(ctx context.Context) *bootSnap {
	s.bootMu.Lock()
	defer s.bootMu.Unlock()
	if s.boot == nil {
		return nil
	}
	if s.boot.byName == nil {
		tags, err := s.repo.ListAllTags(ctx)
		if err != nil {
			s.boot = nil
			return nil
		}
		paths, err := s.repo.ListLinkedToolPaths(ctx)
		if err != nil {
			s.boot = nil
			return nil
		}
		s.boot.byName = make(map[string]*entity.Tag, len(tags))
		for _, t := range tags {
			s.boot.byName[t.Name] = t
		}
		s.boot.withLinks = make(map[string]bool, len(paths))
		for _, p := range paths {
			s.boot.withLinks[p] = true
		}
	}
	return s.boot
}

// EndBoot drops the boot snapshot. Call once boot is done; every later
// call reads the DB directly.
func (s *Service) EndBoot() {
	s.bootMu.Lock()
	s.boot = nil
	s.bootMu.Unlock()
}

func NewService(db *gorm.DB) *Service {
	return &Service{repo: newRepo(db), boot: &bootSnap{}}
}

// GroupTags returns tags that should render as groups on the home page,
// ordered by sort_order then name.
func (s *Service) GroupTags(ctx context.Context) ([]*entity.Tag, error) {
	return s.repo.ListGroupTags(ctx)
}

// EnsureToolDefaultTags seeds DefaultTags for a tool on startup. For each
// spec it ensures the global tag exists by name (creating it with the
// declared flags if missing; existing tags are left untouched EXCEPT for
// the IsSystem flag — see below). It then links every spec tag to toolPath
// only when the tool has *no* tool_tag rows yet — so an admin who later
// unlinks a tag won't see it return after a restart.
//
// IsSystem is special: it is code-owned (admins cannot toggle it from UI),
// so this function force-syncs the flag on EXISTING rows whose default
// declares IsSystem=true. That way a tag created before the IsSystem
// schema landed gets backfilled with the flag on the next boot — without
// it, the admin/repo guards (UpdateTag/DeleteTag/SetUserTags) wouldn't
// recognize the row as protected.
func (s *Service) EnsureToolDefaultTags(ctx context.Context, toolPath string, defaults []tool.DefaultTag) error {
	if len(defaults) == 0 {
		return nil
	}
	snap := s.bootSnapshot(ctx)
	tagIDs := make([]string, 0, len(defaults))
	for _, d := range defaults {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		var t *entity.Tag
		var err error
		if snap != nil {
			s.bootMu.Lock()
			if hit, ok := snap.byName[name]; ok {
				cp := *hit
				t = &cp
			} else {
				err = gorm.ErrRecordNotFound
			}
			s.bootMu.Unlock()
		} else {
			t, err = s.repo.GetTagByName(ctx, name)
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			t = &entity.Tag{
				Name:        name,
				Description: strings.TrimSpace(d.Description),
				IsGroup:     d.IsGroup,
				IsFilter:    d.IsFilter,
				IsSystem:    d.IsSystem,
				SortOrder:   d.SortOrder,
			}
			if err := s.repo.CreateTag(ctx, t); err != nil {
				// Another writer may have created it since the snapshot:
				// re-read before giving up.
				if got, gerr := s.repo.GetTagByName(ctx, name); gerr == nil {
					t = got
				} else {
					log.Ctx(ctx).Error().Msgf("seed tag %q for %s: %s", name, toolPath, err.Error())
					continue
				}
			}
			s.snapPutTag(snap, t)
		} else if err != nil {
			log.Ctx(ctx).Error().Msgf("lookup tag %q for %s: %s", name, toolPath, err.Error())
			continue
		} else if d.IsSystem && !t.IsSystem {
			if err := s.repo.SetIsSystem(ctx, t.ID, true); err != nil {
				log.Ctx(ctx).Error().Msgf("backfill is_system on tag %q: %s", name, err.Error())
			} else {
				t.IsSystem = true
				s.snapPutTag(snap, t)
			}
		}
		tagIDs = append(tagIDs, t.ID)
	}
	if len(tagIDs) == 0 {
		return nil
	}
	if snap != nil {
		s.bootMu.Lock()
		linked := snap.withLinks[toolPath]
		s.bootMu.Unlock()
		if linked {
			return nil
		}
	}
	// Not linked per snapshot (or no snapshot): confirm against the DB
	// before writing, so the rule "never re-link a tool that has links"
	// holds even if another writer linked it meanwhile.
	hasLinks, err := s.repo.HasToolTags(ctx, toolPath)
	if err != nil {
		return err
	}
	if hasLinks {
		return nil
	}
	for _, id := range tagIDs {
		if err := s.repo.LinkToolTag(ctx, toolPath, id); err != nil {
			log.Ctx(ctx).Error().Msgf("link tag %s to %s: %s", id, toolPath, err.Error())
		}
	}
	if snap != nil {
		s.bootMu.Lock()
		snap.withLinks[toolPath] = true
		s.bootMu.Unlock()
	}
	return nil
}

func (s *Service) snapPutTag(snap *bootSnap, t *entity.Tag) {
	if snap == nil || t == nil {
		return
	}
	cp := *t
	s.bootMu.Lock()
	snap.byName[cp.Name] = &cp
	s.bootMu.Unlock()
}

// SwapToolTag moves toolPath from the tag named from onto to, for a tool
// whose DefaultTags changed after it was first seeded (EnsureToolDefaultTags
// links only on first registration). It acts only while toolPath still
// carries from, so it runs once: after the swap, or after an admin unlinks
// from by hand, it is a no-op and later admin edits survive restarts.
func (s *Service) SwapToolTag(ctx context.Context, toolPath, from string, to tool.DefaultTag) error {
	old, err := s.repo.GetTagByName(ctx, from)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	linked, err := s.repo.ToolHasTag(ctx, toolPath, old.ID)
	if err != nil || !linked {
		return err
	}
	nt, err := s.repo.GetTagByName(ctx, to.Name)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		nt = &entity.Tag{Name: to.Name, Description: to.Description, IsGroup: to.IsGroup, IsFilter: to.IsFilter, IsSystem: to.IsSystem, SortOrder: to.SortOrder}
		err = s.repo.CreateTag(ctx, nt)
	}
	if err != nil {
		return err
	}
	if err := s.repo.LinkToolTag(ctx, toolPath, nt.ID); err != nil {
		return err
	}
	return s.repo.UnlinkToolTag(ctx, toolPath, old.ID)
}

// TagsByIDs returns Tag rows for the given ids. Used by surfaces that
// have a list of tag ids from ToolTagIDs and want to render names/flags.
func (s *Service) TagsByIDs(ctx context.Context, ids []string) ([]*entity.Tag, error) {
	return s.repo.TagsByIDs(ctx, ids)
}

// SyncSystemTagsForAllAdmins reconciles UserTag rows so every existing
// admin carries every Tag flagged IsSystem. Idempotent — uses
// FirstOrCreate per (user, tag) pair.
//
// Called once at boot (after EnsureToolDefaultTags has had a chance to
// seed System tags) so admins who existed before the System-tag schema
// landed are auto-granted access to System-gated items. Per-user role
// changes after boot are handled inline by admin.Repo.SetRole — this
// boot call only catches the migration-time backfill.
func (s *Service) SyncSystemTagsForAllAdmins(ctx context.Context) error {
	return s.repo.SyncSystemTagsForAllAdmins(ctx)
}

// CreateOwnerTag creates a tag named "owner:{connectorID}" (IsFilter=true),
// links it to the connector row path, and links it to the given userID.
// Idempotent — if the tag already exists the existing tag is reused.
// Call this whenever a new connector instance row is created by a user.
func (s *Service) CreateOwnerTag(ctx context.Context, connectorID, userID string) error {
	return s.CreatePathOwnerTag(ctx, connectorID, "/connectors/"+connectorID, userID)
}

// CreatePathOwnerTag is CreateOwnerTag for any tool path: it creates
// "owner:{resourceID}" (IsFilter=true), links it to toolPath so the
// resource is filtered by it, and links userID as a holder (SetOwnerTx,
// OwnerAdd). Idempotent.
// Remove it with DeleteResourceOwnerTag(resourceID).
func (s *Service) CreatePathOwnerTag(ctx context.Context, resourceID, toolPath, userID string) error {
	return s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return SetOwnerTx(tx, resourceID, toolPath, "", userID, OwnerAdd)
	})
}

// SetSoleOwner makes userID the one holder of "owner:{resourceID}" and, when
// toolPath is given, links the tag to it (SetOwnerTx, OwnerSole). userID ==
// "" leaves it ownerless.
func (s *Service) SetSoleOwner(ctx context.Context, resourceID, toolPath, userID string) error {
	return s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return SetOwnerTx(tx, resourceID, toolPath, "", userID, OwnerSole)
	})
}

// DeleteOwnerTag removes the "owner:{connectorID}" tag and all its
// ToolTag + UserTag associations. Call this when a connector instance is deleted.
func (s *Service) DeleteOwnerTag(ctx context.Context, connectorID string) error {
	name := "owner:" + connectorID
	t, err := s.repo.GetTagByNameExact(ctx, name)
	if err != nil {
		return nil // tag doesn't exist — nothing to clean up
	}
	return s.repo.DeleteTag(ctx, t.ID)
}

// UserCarriesTagName reports whether the user carries the tag with this
// exact name. A missing tag is false, not an error.
func (s *Service) UserCarriesTagName(ctx context.Context, userID, name string) (bool, error) {
	if userID == "" || name == "" {
		return false, nil
	}
	t, err := s.repo.GetTagByNameExact(ctx, name)
	if err != nil {
		return false, nil
	}
	return s.repo.UserCarriesTag(ctx, userID, t.ID)
}

// UserOwnsConnector reports whether the user carries the owner tag for the
// given connector instance. Used by canConfigureRow / canConnectSSO.
func (s *Service) UserOwnsConnector(ctx context.Context, userID, connectorID string) (bool, error) {
	name := "owner:" + connectorID
	t, err := s.repo.GetTagByNameExact(ctx, name)
	if err != nil {
		return false, nil // no owner tag = not owned
	}
	return s.repo.UserCarriesTag(ctx, userID, t.ID)
}

// CreateResourceOwnerTag creates an owner tag for a generic resource
// (project, workflow, skill). Unlike CreateOwnerTag it does NOT link
// a tool-path row — it only creates the tag and links it to the user.
// The tag name is "owner:{resourceID}". Idempotent.
func (s *Service) CreateResourceOwnerTag(ctx context.Context, resourceID, userID string) error {
	if resourceID == "" || userID == "" {
		return nil
	}
	return s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return SetOwnerTx(tx, resourceID, "", "", userID, OwnerAdd)
	})
}

// AccessibleResourceIDs returns the set of resource IDs the user has access
// to (carries an "owner:<id>" tag for), in one query. Use this to filter a
// list of sessions/projects by access instead of calling UserOwnsResource
// per resource (which is an N+1 of two queries each).
func (s *Service) AccessibleResourceIDs(ctx context.Context, userID string) (map[string]struct{}, error) {
	if userID == "" {
		return map[string]struct{}{}, nil
	}
	ids, err := s.repo.OwnedResourceIDs(ctx, userID)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set, nil
}

// UserOwnsResource reports whether the user carries the owner tag for
// the given resource ID. Returns false (not error) when tag doesn't exist.
func (s *Service) UserOwnsResource(ctx context.Context, userID, resourceID string) (bool, error) {
	if resourceID == "" || userID == "" {
		return false, nil
	}
	name := "owner:" + resourceID
	t, err := s.repo.GetTagByNameExact(ctx, name)
	if err != nil {
		return false, nil
	}
	return s.repo.UserCarriesTag(ctx, userID, t.ID)
}

// DeleteResourceOwnerTag removes the owner tag for the resource and all
// its UserTag associations. Safe to call when tag doesn't exist.
func (s *Service) DeleteResourceOwnerTag(ctx context.Context, resourceID string) error {
	if resourceID == "" {
		return nil
	}
	name := "owner:" + resourceID
	t, err := s.repo.GetTagByNameExact(ctx, name)
	if err != nil {
		return nil
	}
	return s.repo.DeleteTag(ctx, t.ID)
}

// MoveResourceTags carries a renamed resource's tags over in ONE
// transaction: every tag on each old path is re-linked to its new path
// (paths maps old → new), and "owner:{oldID}" becomes "owner:{newID}"
// (skipped when either is empty or they match). Either all of it lands or
// none of it does, so a failed rename cannot leave the resource untagged.
func (s *Service) MoveResourceTags(ctx context.Context, paths map[string]string, oldID, newID string) error {
	return s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for oldPath, newPath := range paths {
			if oldPath == newPath {
				continue
			}
			if err := tx.Model(&entity.ToolTag{}).
				Where("tool_path = ?", oldPath).
				Update("tool_path", newPath).Error; err != nil {
				return err
			}
		}
		if oldID == "" || newID == "" || oldID == newID {
			return nil
		}
		return tx.Model(&entity.Tag{}).
			Where("name = ?", "owner:"+oldID).
			Update("name", "owner:"+newID).Error
	})
}

// ClearToolPaths unlinks every tag from the given paths — the resource
// behind them is gone.
func (s *Service) ClearToolPaths(ctx context.Context, paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	return s.repo.db.WithContext(ctx).Where("tool_path IN ?", paths).Delete(&entity.ToolTag{}).Error
}

// ToolTagIDs returns a map from tool_path to the list of tag ids it has.
func (s *Service) ToolTagIDs(ctx context.Context, toolPaths []string) (map[string][]string, error) {
	out := make(map[string][]string)
	if len(toolPaths) == 0 {
		return out, nil
	}
	rows, err := s.repo.ListToolTags(ctx, toolPaths)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ToolPath] = append(out[r.ToolPath], r.TagID)
	}
	return out, nil
}

// PrivateResourceIDs reports, for each tool path, whether the resource is
// "private": it carries an `owner:<...>` marker tag. A private resource is
// visible only to its owner + admins until an admin adds a real sharing
// tag. The returned map is keyed by the RESOURCE ID (the last path
// segment, e.g. "/connectors/<id>" → "<id>"); only private resources are
// present (value always true). This is the shared primitive behind the
// manager's connector list "🔒 Private / Everyone" badge and the workflow
// palette's "Mine / Shared" badge — keep both callers on this so the two
// surfaces never drift.
func (s *Service) PrivateResourceIDs(ctx context.Context, toolPaths []string) (map[string]bool, error) {
	private := map[string]bool{}
	if len(toolPaths) == 0 {
		return private, nil
	}
	idsByPath, err := s.ToolTagIDs(ctx, toolPaths)
	if err != nil {
		return nil, err
	}
	uniq := map[string]struct{}{}
	for _, ids := range idsByPath {
		for _, id := range ids {
			uniq[id] = struct{}{}
		}
	}
	if len(uniq) == 0 {
		return private, nil
	}
	all := make([]string, 0, len(uniq))
	for id := range uniq {
		all = append(all, id)
	}
	tagRows, err := s.TagsByIDs(ctx, all)
	if err != nil {
		return nil, err
	}
	nameByID := make(map[string]string, len(tagRows))
	for _, t := range tagRows {
		nameByID[t.ID] = t.Name
	}
	for path, ids := range idsByPath {
		rid := path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			rid = path[i+1:]
		}
		for _, id := range ids {
			if strings.HasPrefix(nameByID[id], "owner:") {
				private[rid] = true
				break
			}
		}
	}
	return private, nil
}
