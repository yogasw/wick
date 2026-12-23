package connectors

import (
	"context"
	"errors"

	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
)

// JoinCatalogRow stays inside core. Never serialize it onto the Gate wire;
// only opaque stable record keys are supplied to the remote union authority.
type JoinCatalogRow struct {
	Identity JoinConnectorIdentity
	Label    string
}

// JoinCatalog obtains a snapshot of metadata belonging to the unique approved
// installation owner. Fixed/system connectors, unknown modules, and rows
// belonging to other principals are excluded. No credential fields are read.
func (s *Service) JoinCatalog(ctx context.Context, workspace string, authorize func(context.Context) error) (string, []JoinCatalogRow, error) {
	if s == nil || s.repo == nil || !joinID(workspace, 128) || authorize == nil || authorize(ctx) != nil {
		return "", nil, ErrJoinDenied
	}
	var owner string
	var rows []JoinCatalogRow
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var owners []entity.User
		if err := tx.Select("id", "approved", "is_owner").Where("approved = ? AND is_owner = ?", true, true).Limit(2).Find(&owners).Error; err != nil || len(owners) != 1 || !joinUUID(owners[0].ID) {
			return ErrJoinDenied
		}
		owner = owners[0].ID
		var connectors []entity.Connector
		if err := tx.Select("id", "key", "label", "created_by").Where("created_by = ?", owner).Order("id ASC").Limit(1025).Find(&connectors).Error; err != nil || len(connectors) > 1024 {
			return ErrJoinDenied
		}
		for _, c := range connectors {
			mod, ok := s.Module(c.Key)
			if !ok || mod.Meta.Fixed {
				continue
			}
			if !joinUUID(c.ID) || !joinID(c.Key, 100) || !joinLabel(c.Label) {
				return ErrJoinDenied
			}
			id := JoinConnectorIdentity{Workspace: workspace, LocalID: c.ID, Kind: c.Key, Owner: owner}
			var mapped entity.ConnectorJoinMapping
			e := tx.Where("local_id = ?", c.ID).Take(&mapped).Error
			if e == nil {
				if mapped.Workspace != workspace || mapped.Kind != c.Key || !joinID(mapped.StableID, 128) {
					return ErrJoinConflict
				}
				id.StableID = mapped.StableID
			} else if !errors.Is(e, gorm.ErrRecordNotFound) {
				return ErrJoinDenied
			}
			rows = append(rows, JoinCatalogRow{Identity: id, Label: c.Label})
		}
		return nil
	})
	if err != nil || authorize(ctx) != nil {
		return "", nil, ErrJoinDenied
	}
	return owner, rows, nil
}
