package record

// MergeReadonlyBinding merges a sticky runtime ID and its durable OS-sandbox evidence. The first binding owns the
// identity; sandbox evidence is an intersection so any copy reporting false can only keep the boundary closed.
func MergeReadonlyBinding(runtimeID *string, sandbox *bool, incomingID string, incomingSandbox bool) {
	if runtimeID == nil || incomingID == "" {
		return
	}
	if *runtimeID == "" {
		*runtimeID = incomingID
		if sandbox != nil {
			*sandbox = incomingSandbox
		}
		return
	}
	if *runtimeID == incomingID && sandbox != nil && !incomingSandbox {
		*sandbox = false
	}
}

func PreserveReadonlyBinding(dstDispatch *bool, dstRuntime *string, dstSandbox *bool,
	oldDispatch bool, oldRuntime string, oldSandbox bool,
) {
	if dstDispatch != nil && oldDispatch {
		*dstDispatch = true
	}
	if oldRuntime == "" || dstRuntime == nil {
		return
	}
	if *dstRuntime != oldRuntime {
		*dstRuntime = oldRuntime
		if dstSandbox != nil {
			*dstSandbox = oldSandbox
		}
		return
	}
	if dstSandbox != nil {
		*dstSandbox = oldSandbox && *dstSandbox
	}
}
