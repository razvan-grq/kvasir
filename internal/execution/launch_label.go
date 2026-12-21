package execution

// PublicLaunchLabel applies the same identifier and privacy rules to requested
// launch settings as to observed model IDs. The legacy reader must also apply
// it before displaying values recorded by older versions.
func PublicLaunchLabel(s string) string {
	if !isValidServedModelID(s) {
		return ""
	}
	return s
}
