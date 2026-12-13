package tags

import (
	"context"
	"github.com/yogasw/wick/pkg/tool"
	"gorm.io/gorm"
)

// MigrateDefaultTags follows EnsureToolDefaultTags, which creates the new
// tags but leaves existing links untouched. Never overwrite a customized set.
func (s *Service) MigrateDefaultTags(ctx context.Context, path string, previous []string, defaults []tool.DefaultTag) error {
	if len(previous) == 0 || len(defaults) == 0 {
		return nil
	}
	return s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r := newRepo(tx)
		links, err := r.ListToolTags(ctx, []string{path})
		if err != nil || len(links) != len(previous) {
			return err
		}
		ids := make([]string, 0, len(links))
		for _, l := range links {
			ids = append(ids, l.TagID)
		}
		current, err := r.TagsByIDs(ctx, ids)
		if err != nil || len(current) != len(previous) {
			return err
		}
		old := map[string]string{}
		for _, tag := range current {
			old[tag.Name] = tag.ID
		}
		for _, name := range previous {
			if old[name] == "" {
				return nil
			}
		}
		for _, d := range defaults {
			if old[d.Name] != "" {
				delete(old, d.Name)
				continue
			}
			tag, err := r.GetTagByName(ctx, d.Name)
			if err != nil {
				return err
			}
			if err := r.LinkToolTag(ctx, path, tag.ID); err != nil {
				return err
			}
		}
		for _, id := range old {
			if err := r.UnlinkToolTag(ctx, path, id); err != nil {
				return err
			}
		}
		return nil
	})
}
