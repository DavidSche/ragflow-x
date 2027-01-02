// Package password provides bcrypt password hashing helpers.
package password

import "golang.org/x/crypto/bcrypt"

// Hash returns a bcrypt hash of the given plaintext password at the default cost.
func Hash(plain string) (string, error) {
	return HashWithCost(plain, bcrypt.DefaultCost)
}

// HashWithCost returns a bcrypt hash of the given plaintext password at cost.
// Callers must pass a valid bcrypt cost; production code uses Hash so the cost
// stays at bcrypt.DefaultCost.
func HashWithCost(plain string, cost int) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), cost)
	return string(b), err
}

// Verify reports whether plain matches the stored hash.
func Verify(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}
