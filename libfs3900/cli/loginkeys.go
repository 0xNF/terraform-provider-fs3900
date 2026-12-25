package cli

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

// A LoginKey is an SSH public key that a login account accepts.
type LoginKey struct {
	Username    string
	Type        string // e.g. "ssh-rsa"
	PublicKey   string // type and base64 data, without the comment
	Comment     string
	Fingerprint string // "SHA256:..."
}

// keyListWidth is where the switch breaks lines in `show public-key user`,
// whatever `terminal width` says.
const keyListWidth = 78

var (
	keyUserRE  = regexp.MustCompile(`^(\S+):$`)
	keyStartRE = regexp.MustCompile(`^(ssh-|ecdsa-|sk-)\S+ `)
)

// LoginKeys returns the SSH public keys of all login accounts, from
// `show public-key user`; the running-config does not mention them.
func (c *Client) LoginKeys(ctx context.Context) ([]LoginKey, error) {
	const cmd = "show public-key user"
	out, err := c.Exec(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if errorRE.MatchString(out) {
		return nil, &CommandError{Command: cmd, Output: out}
	}
	return ParseLoginKeys(out)
}

// ParseLoginKeys parses the output of `show public-key user`: a line with
// the account name and a colon, then its key in authorized_keys format,
// broken every 78 characters. A key that cannot be read is an error, so that
// it does not go unnoticed.
func ParseLoginKeys(text string) ([]LoginKey, error) {
	var keys []LoginKey
	user, pending := "", ""
	flush := func() error {
		if strings.TrimSpace(pending) == "" {
			return nil
		}
		pub, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(pending)))
		if err != nil {
			return fmt.Errorf("cannot read a login key of account %q in `show public-key user`: %w", user, err)
		}
		keys = append(keys, LoginKey{
			Username:    user,
			Type:        pub.Type(),
			PublicKey:   strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))),
			Comment:     comment,
			Fingerprint: ssh.FingerprintSHA256(pub),
		})
		pending = ""
		return nil
	}
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, " \t\r")
		m := keyUserRE.FindStringSubmatch(l)
		if m != nil || l == "" || keyStartRE.MatchString(l) {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		switch {
		case m != nil:
			user = m[1]
		case l == "":
		case user == "":
			return nil, fmt.Errorf("`show public-key user` printed something other than login keys: %q", l)
		default:
			// Lines are full except the last; one that looks shorter
			// ended in a space, which was trimmed.
			if n := len(pending) % keyListWidth; n != 0 {
				pending += strings.Repeat(" ", keyListWidth-n)
			}
			pending += l
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return keys, nil
}
