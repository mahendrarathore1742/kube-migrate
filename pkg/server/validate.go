package server

import (
	"context"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
	"github.com/kube-migrate/kube-migrate/pkg/validator"
)

// ValidationResult is the response for /api/validate.
type ValidationResult = validator.ValidationResult

// Check is a single validation check result.
type Check = validator.Check

func validateMigration(sc *scanner.Scanner, target string) *ValidationResult {
	return validator.Validate(context.Background(), sc, target, validator.Options{})
}

func buildSteps(target, phase string, _ bool) []string {
	return validator.BuildSteps(target, phase)
}

func boolToStatus(b bool) string {
	if b {
		return "pass"
	}
	return "fail"
}

func boolToDetail(b bool, pass, fail string) string {
	if b {
		return pass
	}
	return fail
}
