package journal

import (
	"errors"
	"fmt"
	"os"
)

// OwnerMigrationFaultEnv is the hermetic test seam that makes one named stage
// of a conversion fail. It is a TEST SEAM, in the same family as FLIP_NOW:
// there is no configuration key for it and no command flag, and with the
// variable unset every call below is a branch that returns nil.
//
// It exists because the interesting property of this converter is not what it
// does when everything works. "A precommit failure leaves the complete legacy
// journal" and "an interruption after commit leaves the complete owned
// journal" are the guarantees an operator actually relies on, and neither can
// be tested by a suite that can only ask for success. Injecting the failure at
// an exact stage is what lets a compiled-binary test open the result
// afterwards and prove it is one whole journal rather than a mixture.
const OwnerMigrationFaultEnv = "FLIP_OWNER_MIGRATION_FAIL_AT"

// The injectable stages, in the order a conversion reaches them.
const (
	ownerMigrationFaultBackupCreate = "backup_create"
	ownerMigrationFaultBackupVerify = "backup_verify"
	// Inside the conversion transaction.
	ownerMigrationFaultTargetCreated     = "target_created"
	ownerMigrationFaultCopying           = "copying"
	ownerMigrationFaultBeforeReplacement = "before_replacement"
	ownerMigrationFaultAfterReplacement  = "after_replacement"
	ownerMigrationFaultFinalValidation   = "final_validation"
	// Around the durable recovery evidence.
	ownerMigrationFaultReportPrepare  = "report_prepare"
	ownerMigrationFaultReportFinalize = "report_finalize"
	// A hard stop, simulating a killed process rather than a returned error.
	ownerMigrationFaultInterruptAfterCommit = "interrupt_after_commit"
)

// OwnerMigrationInterruptExitCode is the status the process exits with when
// the interruption seam fires. It is distinct from the CLI's generic failure
// status so a test can tell "the seam stopped the process here" apart from
// "the command failed".
const OwnerMigrationInterruptExitCode = 70

// injectedOwnerMigrationFault returns an error when this stage is the one the
// seam names.
func injectedOwnerMigrationFault(stage string) error {
	if os.Getenv(OwnerMigrationFaultEnv) != stage {
		return nil
	}
	return fmt.Errorf("owner migration: injected failure at stage %q (%s)", stage, OwnerMigrationFaultEnv)
}

// interruptOwnerMigrationIfRequested ends the process immediately, without
// unwinding, when the seam names this stage.
//
// The abruptness is the point: a returned error would let deferred cleanup and
// report finalization run, which is the opposite of the interruption being
// simulated. Nothing here is reachable without the environment variable set.
func interruptOwnerMigrationIfRequested(stage string) {
	if os.Getenv(OwnerMigrationFaultEnv) != stage {
		return
	}
	fmt.Fprintf(os.Stderr, "owner migration: injected interruption at stage %q (%s)\n", stage, OwnerMigrationFaultEnv)
	os.Exit(OwnerMigrationInterruptExitCode)
}

// validateOwnerMigrationFaultStage refuses an unrecognized stage name. A typo
// that silently disabled fault injection would turn every failure test into a
// success test that still passed.
func validateOwnerMigrationFaultStage() error {
	stage := os.Getenv(OwnerMigrationFaultEnv)
	if stage == "" {
		return nil
	}
	for _, known := range []string{
		ownerMigrationFaultBackupCreate, ownerMigrationFaultBackupVerify,
		ownerMigrationFaultTargetCreated, ownerMigrationFaultCopying,
		ownerMigrationFaultBeforeReplacement, ownerMigrationFaultAfterReplacement,
		ownerMigrationFaultFinalValidation, ownerMigrationFaultReportPrepare,
		ownerMigrationFaultReportFinalize, ownerMigrationFaultInterruptAfterCommit,
	} {
		if stage == known {
			return nil
		}
	}
	return errors.New("owner migration: " + OwnerMigrationFaultEnv + " names an unknown stage")
}
