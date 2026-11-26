// Package ingress verifies and validates Smartcar webhook requests.
package ingress

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
)

func verifySignature(managementToken []byte, body []byte, signature string) bool {
	if len(signature) != hex.EncodedLen(sha256.Size) {
		return false
	}
	presented, err := hex.DecodeString(signature)
	if err != nil || len(presented) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, managementToken)
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)
	return subtle.ConstantTimeCompare(expected, presented) == 1
}

func challengeSignature(managementToken []byte, challenge string) string {
	mac := hmac.New(sha256.New, managementToken)
	_, _ = mac.Write([]byte(challenge))
	return hex.EncodeToString(mac.Sum(nil))
}
