package main

import "context"

// Keep unverified lineage for erasure but never authorize recall with it.
// The single writer intent protects submission only. Other documents can
// now run concurrently in the provider.
func (b *bank) saveSubmission(ctx context.Context, in *intent) (receipt, error) {
	var r receipt
	err := b.update(ctx, func() error {
		cur := b.state.Intent
		if cur == nil || cur.ID != in.ID || cur.ProviderID != in.ProviderID || cur.Document == nil {
			return errBusy
		}
		d := *cur.Document
		d.Uncommitted = true
		d.Operations = append(d.Operations, cur.ProviderID)
		b.state.Documents[cur.DocumentID] = d
		r = b.pending("retain_operation")
		r.Status = "submitted"
		b.state.Receipts[cur.ID] = savedReceipt{Fingerprint: cur.Fingerprint, Scope: cur.Scope, Visibility: cur.Visibility, Result: r}
		b.state.Intent = nil
		b.state.Generation++
		return b.save()
	})
	return r, err
}

// Poll once per replay, outside the bank lock. A late completion must
// never resurrect a document purged while the readback was in flight.
func (b *bank) pollSubmission(ctx context.Context, saved savedReceipt) (receipt, error) {
	r := saved.Result
	d, ok := b.state.Documents[r.DocumentID]
	if ok && d.Purged {
		r.Status = "cancelled"
		return r, nil
	}
	if !ok || d.Digest != saved.Fingerprint || b.state.Rebuild {
		return receipt{}, errConflict
	}
	b.release()
	op, err := b.client.operationStatus(ctx, b.path, r.ProviderOperation)
	pruned := false
	if missing(err) {
		op = providerOperation{ID: r.ProviderOperation, Status: "not_found"}
		err = nil
	}
	if err != nil {
		return r, nil
	}
	switch op.Status {
	case "not_found":
		// A pruned terminal operation no longer reports whether it committed.
		// Verify the document: a matching readback completes it, while a missing
		// or mismatched document fails so the host can submit new work.
		pruned = true
		if _, err := b.readDocument(ctx, d); err != nil {
			if err != errConflict {
				return r, nil
			}
			op.Status = "failed"
		} else {
			op.Status = "completed"
		}
	case "completed":
		if _, err := b.readDocument(ctx, d); err != nil {
			return r, nil
		}
	case "failed":
	default:
		return r, nil
	}
	err = b.update(ctx, func() error {
		current := b.state.Receipts[r.OperationID].Result
		live := b.state.Documents[r.DocumentID]
		if current.Status != "submitted" || current.ProviderOperation != op.ID || live.Purged || live.Digest != d.Digest || b.state.Intent != nil || b.state.Rebuild {
			return errBusy
		}
		live.Operations = appendOperations(live.Operations, op)
		if op.Status == "failed" {
			r.Status = "failed"
			saved.Result = r
			b.state.Receipts[r.OperationID] = saved
		} else {
			live.Uncommitted = false
			r.Status = "complete"
			r.Pending = nil
			if pruned {
				r.Verified = []string{"operation_absent", "document_readback"}
			} else {
				r.Verified = []string{"operation_completed", "document_readback"}
			}
			saved.Result = r
			b.state.Receipts[r.OperationID] = saved
		}
		b.state.Documents[r.DocumentID] = live
		b.state.Generation++
		return b.save()
	})
	if err == nil && b.changed != nil {
		b.changed("retain_" + r.Status)
	}
	return r, err
}
