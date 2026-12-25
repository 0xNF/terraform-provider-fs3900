package cli

import "regexp"

// secretREs match the part of a command that is a secret, with what comes
// before it in the first group.
var secretREs = []*regexp.Regexp{
	regexp.MustCompile(`(\bsnmp-server community )\S+`),
	regexp.MustCompile(`(\bsnmp-server trap target-address \S+ (?:inform (?:(?:retry|timeout) \d+ )*)?)\S+`),
	regexp.MustCompile(`(\bsnmp-server usm-user \S+ .*?\bauth (?:md5|sha) )\S+`),
	regexp.MustCompile(`(\bsnmp-server usm-user \S+ .*?\bpriv (?:des56|3des|aes128|aes192|aes256) )\S+`),
	regexp.MustCompile(`(\busername \S+ password \d+ )\S+`),
}

// Redact replaces the secrets in commands or running-config lines (SNMP
// communities, v3 passwords and keys, login password hashes) with
// `<redacted>`. Everything the package logs or puts in an error goes
// through it.
func Redact(s string) string {
	for _, re := range secretREs {
		s = re.ReplaceAllString(s, "${1}<redacted>")
	}
	return s
}
