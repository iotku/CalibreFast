package main

import "golang.org/x/crypto/bcrypt"

// Tests create users constantly; at the production cost bcrypt alone took
// most of the test run. The cost isn't what any test checks.
func init() { bcryptCost = bcrypt.MinCost }
