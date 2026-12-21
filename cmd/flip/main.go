// Command flip runs the OSRS Grand Exchange web server and internal research
// and maintenance tools. Process contracts are tested in e2e/ (see e2e/README.md).
package main

import (
	"fmt"
	"os"
	// An Account's timezone is any IANA zone its browser knows, so the
	// server's set must not depend on the host's tzdata.
	_ "time/tzdata"

	"github.com/spf13/cobra"
)

// @title Quality Flipping Algorithm (QFA) trade-log API
// @version 1.0
// @description JSON API of internal/tradelog/web. Public authentication entry points establish durable Browser sessions; Browser-authorized identity and session-management routes accept pending Accounts. Portfolio routes live under /api/characters/{character_id}, resolve that Character inside the authenticated Account, and require the documented Browser policy or Plugin bearer scope. The old unscoped Portfolio routes answer 410 client_update_required. GET /api/me also accepts a Plugin bearer token with any scope. The operational Swagger UI/document require a verified active administrator Browser session. Derived history is FIFO-matched within the path's Character and filtered by half-open [start_ms, end_ms) Unix-millisecond bounds. Any route may answer 503 server_busy with Retry-After when its request lane or work queue is full, or when it has not begun its response 20 seconds after arriving. A refusal from a full lane or queue saved no Recommendation and spent no allowance; one at the 20-second deadline may follow a saved Recommendation, which a retry with the same Idempotency-Key replays without spending more. Either is safe to retry after Retry-After.
// @BasePath /
// @securityDefinitions.apikey BrowserSession
// @in header
// @name Cookie
// @description Send the __Host-flip_session cookie issued by POST /api/auth/login. Swagger 2.0 cannot express a cookie natively, so it is documented as an apiKey in the Cookie header. Routes marked Verified Browser additionally require an active, email-verified Account (403 email_verification_required otherwise). Browser mutations also require the separately documented X-CSRF-Token header; a missing or invalid token returns 403 csrf_invalid before the mutation runs.
// @securityDefinitions.apikey PluginBearer
// @in header
// @name Authorization
// @description Send "Bearer <access_token>", the credential POST /api/auth/token issues. The bearer middleware reloads its Account, Linked device, Plugin session and canonical scope from current journal state on every request; a route documenting this scheme additionally requires the scope its own description names. Malformed, unknown, expired, and revoked credentials are all the same 401; a valid credential missing the route's required scope is 403.
//
//go:generate swag init -g cmd/flip/main.go -d ../.. --parseInternal -o ../../internal/tradelog/web/docs --exclude ../../web,../../e2e,../../runelite-plugin,../../plans,../../data
func main() {
	root := &cobra.Command{
		Use:           "flip",
		Short:         "Quality Flipping Algorithm (QFA) — OSRS Grand Exchange web server and internal tools",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		newExplainCmd(),
		newCollectCmd(),
		newGradeCmd(),
		newCalibrateFillCmd(),
		newBacktestCmd(),
		newDataSummaryCmd(),
		newWebCmd(),
		newScorerCmd(),
		newAccountsCmd(),
		newJournalCmd(),
		newVerifyHTTPSCmd(),
		newTLSReadinessCmd(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
