// Command flip is the Go implementation of the OSRS Grand Exchange flip
// research CLI. It is graded against e2e/ -- see the root CLAUDE.md
// and plans/done/2026_08_22-go-migration.md.
package main

import (
	"fmt"
	"os"
	// An Account's timezone is any IANA zone its browser knows, so the
	// server's set must not depend on the host's tzdata.
	_ "time/tzdata"

	"github.com/spf13/cobra"
)

// @title flip trade-log API
// @version 1.0
// @description JSON API of internal/tradelog/web. Public authentication entry points establish durable Browser sessions; Browser-authorized identity and session-management routes accept pending Accounts. The owned Offer ledger (GET /api/offers, GET /api/last-buy/{item_id}, PUT /api/overrides/{uuid}) additionally requires a verified active Account and serves only that caller Portfolio. GET /api/me additionally accepts a Plugin bearer token (any scope); GET /api/last-buy/{item_id} and GET /api/flips accept one carrying scope trades:read; the Plugin offer-upload routes (POST /api/offers, POST /api/offer-observations) require one carrying scope offers:write. The operational Swagger UI/document require a verified active administrator Browser session. The derived history (GET /api/flips, GET /api/timeseries, GET /api/top-items) likewise requires a verified active Account and is FIFO-matched from that caller Portfolio alone, filtered by half-open [start_ms, end_ms) Unix-millisecond bounds.
// @BasePath /
// @securityDefinitions.apikey BrowserSession
// @in header
// @name Cookie
// @description Send the __Host-flip_session cookie issued by POST /api/auth/login. Swagger 2.0 cannot express a cookie natively, so it is documented as an apiKey in the Cookie header. Routes marked Verified Browser additionally require an active, email-verified Account (403 email_verification_required otherwise). Browser mutations also require the separately documented X-CSRF-Token header; a missing or invalid token returns 403 csrf_invalid before the mutation runs.
// @securityDefinitions.apikey PluginBearer
// @in header
// @name Authorization
// @description Send "Bearer <access_token>", the credential POST /api/auth/token issues. The bearer middleware reloads its Account, Linked device, Plugin session and canonical scope from current journal state on every request (issue #93); a route documenting this scheme additionally requires the scope its own description names. Malformed, unknown, expired, and revoked credentials are all the same 401; a valid credential missing the route's required scope is 403.
//
//go:generate swag init -g cmd/flip/main.go -d ../.. --parseInternal -o ../../internal/tradelog/web/docs --exclude ../../web,../../e2e,../../runelite-plugin,../../plans
func main() {
	root := &cobra.Command{
		Use:           "flip",
		Short:         "OSRS Grand Exchange flip research CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		newExplainCmd(),
		newCollectCmd(),
		newGradeCmd(),
		newCalibrateFillCmd(),
		newBacktestCmd(),
		newWebCmd(),
		newAccountsCmd(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
