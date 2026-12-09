package secret

// submitSecretNames name the submitSecretPatterns, in the same order.
var submitSecretNames = []string{"private-key", "aws-access-key", "api-token", "credential-assignment"}

// ScanRules returns the names of the secret rules text matches (each once, in a stable order):
// the submission patterns and the redaction rules. It never returns matching text, so a caller
// can show the names without echoing a credential.
func ScanRules(text string) []string {
	var out []string
	for i, pattern := range submitSecretPatterns {
		if pattern.MatchString(text) {
			out = append(out, submitSecretNames[i])
		}
	}
	if _, hit := RedactString(text); hit {
		out = append(out, "credential-pattern")
	}
	return out
}
