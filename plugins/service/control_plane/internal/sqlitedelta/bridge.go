// Package sqlitedelta preserves the plugin-facing native delta interface;
// the storage implementation is shared with the Wick core's SQLite pilot.
package sqlitedelta

import "github.com/yogasw/wick/pkg/sqlitedelta"

type (
	Scope                    = sqlitedelta.Scope
	Column                   = sqlitedelta.Column
	Change                   = sqlitedelta.Change
	Batch                    = sqlitedelta.Batch
	Receipt                  = sqlitedelta.Receipt
	Authorizer               = sqlitedelta.Authorizer
	Publisher                = sqlitedelta.Publisher
	DataTableMutationTx      = sqlitedelta.DataTableMutationTx
	DataTableWriteAuthorizer = sqlitedelta.DataTableWriteAuthorizer
)

var (
	ErrScope                    = sqlitedelta.ErrScope
	ErrBatch                    = sqlitedelta.ErrBatch
	ErrCursor                   = sqlitedelta.ErrCursor
	ErrBacklog                  = sqlitedelta.ErrBacklog
	ErrSourceShape              = sqlitedelta.ErrSourceShape
	Install                     = sqlitedelta.Install
	Register                    = sqlitedelta.Register
	Append                      = sqlitedelta.Append
	Next                        = sqlitedelta.Next
	Acknowledge                 = sqlitedelta.Acknowledge
	RunNext                     = sqlitedelta.RunNext
	CaptureDataTableTransaction = sqlitedelta.CaptureDataTableTransaction
)
