package guest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

// Token prefixes. They keep the three kinds apart: a token of one kind is never accepted where
// another is expected.
const (
	PrefixInvite = "gi_"
	PrefixMember = "gm_"
	PrefixTicket = "gv_"
)

// NewToken returns a fresh token with the prefix (32 random bytes, base64url) and the hex SHA-256
// of it, which is all that is ever stored.
func NewToken(prefix string) (plain, hash string) {
	var b [32]byte
	mustRead(b[:])
	plain = prefix + base64.RawURLEncoding.EncodeToString(b[:])
	return plain, HashToken(plain)
}

// HashToken is the stored form of a token: the lower-case hex SHA-256.
func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// tokenMatches compares the hash of a presented token with a stored hash in constant time. The
// presented token must carry the prefix of the expected kind.
func tokenMatches(presented, prefix, storedHash string) bool {
	ok := subtle.ConstantTimeCompare([]byte(HashToken(presented)), []byte(storedHash))
	return strings.HasPrefix(presented, prefix) && storedHash != "" && ok == 1
}

var idEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

func randomID(prefix string, nBytes int) string {
	b := make([]byte, nBytes)
	mustRead(b)
	return prefix + strings.ToLower(idEnc.EncodeToString(b))
}

// newGroupID is "gg-" + 64 random bits (13 base32 characters). The id is not a credential: every
// group route also needs an invite, member or owner token, and /g/{group} answers the same for a
// group that does not exist. 64 bits keep it unguessable while short enough to read out.
func newGroupID() string { return randomID("gg-", 8) }

// newMemberID is "gm-" + 64 random bits.
func newMemberID() string { return randomID("gm-", 8) }

// newFileID is "gf-" + 128 random bits.
func newFileID() string { return randomID("gf-", 16) }

func mustRead(b []byte) {
	if _, err := rand.Read(b); err != nil {
		panic("guest: no randomness: " + err.Error())
	}
}
