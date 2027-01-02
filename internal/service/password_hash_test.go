package service

import "golang.org/x/crypto/bcrypt"

func init() {
	passwordHashCost = bcrypt.MinCost
}
