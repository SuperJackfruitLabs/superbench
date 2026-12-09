package workspaceops

import (
	"context"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/protocolv2"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspacediscard"
)

// discard returns a held workspace to its last confirmed checkpoint for its
// holder, or for an operator on a lease already fenced. Remote writer
// sessions are fenced first, as for checkpoint and release. It runs under
// the lifecycle's managed Git context and changes no workspace row.
func (m Manager) discard(ctx context.Context, r protocolv2.Request, uid uint32) (*Result, error) {
	admin := r.Operation == "discard_admin"
	if !admin {
		if err := m.Store.CheckWorkspaceOwner(r.Key, r.LeaseToken, ""); err != nil {
			return nil, err
		}
	}
	if err := m.fenceRemote(ctx, r.Key, r.LeaseToken, admin); err != nil {
		return nil, err
	}
	repair, err := m.Store.WorkspaceRepair()
	if err != nil {
		return nil, err
	}
	_, ctx, err = m.Store.WorkspaceArchiveAdministration(ctx)
	if err != nil {
		return nil, err
	}
	out, err := workspacediscard.Manager{Lifecycle: repair.Lifecycle}.Discard(ctx, workspacediscard.Request{Key: r.Key, Token: r.LeaseToken, Admin: admin, RequestID: r.RequestID, UID: uid})
	if out == nil {
		return nil, err
	}
	res := result(out.Bench, "", false)
	res.Discard = out
	return res, err
}

// ReceiptAnswer is the answer to a retried discard whose receipt is in doubt:
// it names the discard the request kept, or says it kept none, in which case
// no file was removed. Every other answer passes through unchanged.
func ReceiptAnswer(state string, r protocolv2.Request, uid uint32) func(int, string, string) (int, string, string) {
	return func(status int, code, message string) (int, string, string) {
		if code != "operation_in_doubt" || r.Operation != "discard" && r.Operation != "discard_admin" {
			return status, code, message
		}
		if id, ok := workspacediscard.Retained(state, r.Key, uid, r.RequestID); ok {
			return status, code, "discard did not finish; the changes are retained as " + id + "; inspect the workspace before using another request id"
		}
		return status, code, "discard did not finish and kept nothing, so no file was removed; inspect the workspace before using another request id"
	}
}
