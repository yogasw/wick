package entity

// ConnectorJoinMapping records a reviewed workspace identity mapping. A local
// connector can be mapped only once, even across workspaces. It deliberately
// survives connector deletion: a stale receipt cannot recreate a deleted row.
type ConnectorJoinMapping struct {
	Workspace string `gorm:"type:varchar(128);primaryKey"`
	StableID  string `gorm:"type:varchar(128);primaryKey"`
	LocalID   string `gorm:"type:varchar(36);uniqueIndex;not null"`
	Kind      string `gorm:"type:varchar(100);not null"`
}

// ConnectorJoinReceipt commits mutation and acknowledgement evidence together.
// It is keyed by the immutable authenticated receipt digest, not a network
// retry identifier. RequestDigest binds the exact approved local operation.
type ConnectorJoinReceipt struct {
	Receipt       string `gorm:"type:varchar(64);primaryKey"`
	RequestDigest string `gorm:"type:varchar(64);not null"`
	LocalID       string `gorm:"type:varchar(36);not null"`
}
