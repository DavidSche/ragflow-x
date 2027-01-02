package service

import "github.com/ragflow-x/ragflow-x/internal/pkg/password"

// passwordHashCost is zero in production, meaning password.Hash keeps bcrypt's
// default cost. Service tests lower it in init() so thousands of fixture
// accounts do not each pay the full bcrypt cost under the race detector; the
// resulting hashes still verify through password.Verify.
var passwordHashCost int

func hashPassword(plain string) (string, error) {
	if passwordHashCost <= 0 {
		return password.Hash(plain)
	}
	return password.HashWithCost(plain, passwordHashCost)
}
