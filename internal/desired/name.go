package desired

import "strings"

// SameName reports whether two names are the same for duplicate detection.
// It is case-insensitive — matching SQL Server's default name collation, so
// "Foo" and "foo" are the same name and collide in a validation namespace.
func SameName(a, b string) bool {
	return strings.ToLower(a) == strings.ToLower(b) //nolint:staticcheck // SA6005 suggests EqualFold, but that would change behavior: EqualFold("İ", "i") is false while ToLower("İ") == "i", so SameName("İ", "i") would flip from true to false — SQL Server's collation treats these as the same name (golang/go#52204, dominikh/go-tools#1246).
}

// containsFold reports whether name appears in names, compared with
// SameName. Namespace membership decisions everywhere in validation go
// through this helper so the duplicate-detection contract has a single
// implementation.
func containsFold(names []string, name string) bool {
	for _, n := range names {
		if SameName(n, name) {
			return true
		}
	}
	return false
}
