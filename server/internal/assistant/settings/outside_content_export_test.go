package settings

// ManagerCatalogKeys are the manager's settings, for the tests that walk every one.
func ManagerCatalogKeys() []string {
	keys := make([]string, 0, len(managerCatalog()))
	for key := range managerCatalog() {
		keys = append(keys, key)
	}
	return keys
}
