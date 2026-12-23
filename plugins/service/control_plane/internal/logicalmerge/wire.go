package logicalmerge

import (
	"crypto/ecdsa"
	"github.com/yogasw/wick/pkg/replica"
)

type LogicalWireRecipient = replica.LogicalWireRecipient
type LogicalPublication = replica.LogicalPublication
type LogicalReceipt = replica.LogicalReceipt
type LogicalDelivery = replica.LogicalDelivery
type OutgoingLogical = replica.OutgoingLogical

func PrepareLogicalPublication(graph string, p ProtectedMetadata) (OutgoingLogical, error) {
	return replica.PrepareLogicalPublication(graph, p)
}
func PrepareLogicalTombstone(graph string, e Event, r []Recipient) (OutgoingLogical, error) {
	return replica.PrepareLogicalTombstone(graph, e, r)
}
func VerifyLogicalDelivery(d LogicalDelivery, graph, workspace string, e Recipient, pub *ecdsa.PublicKey) error {
	return replica.VerifyLogicalDelivery(d, graph, workspace, e, pub)
}
func VerifyLogicalDownload(d LogicalDelivery, b, w []byte) error {
	return replica.VerifyLogicalDownload(d, b, w)
}
func ValidateOutgoingLogical(o OutgoingLogical, graph, workspace, actor string) (LogicalPublication, error) {
	return replica.ValidateOutgoingLogical(o, graph, workspace, actor)
}
