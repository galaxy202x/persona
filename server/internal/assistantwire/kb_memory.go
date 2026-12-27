package assistantwire

// Owner-direct project memory routes (#33599), relayed to the knowledge component like the project lessons routes.
// They are deliberately absent from extwire.RouteScopes: only the owner's full-access apps may call them, and an
// extension token is turned away at the hub. The domain file keeps the frozen Routes literal in bus.go unchanged.
const (
	// RouteKBProjectMemory lists the effective project memory records with their exact retire ids.
	RouteKBProjectMemory = "GET /api/v1/kb/projects/{id}/memory"
	// RouteKBProjectMemoryRetire appends a memory_retired tombstone for one record.
	RouteKBProjectMemoryRetire = "DELETE /api/v1/kb/projects/{id}/memory/{record}"
)

func init() {
	Routes = append(Routes, RouteKBProjectMemory, RouteKBProjectMemoryRetire)
}
