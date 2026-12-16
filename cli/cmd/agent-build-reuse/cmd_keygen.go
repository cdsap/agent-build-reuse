package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/cdsap/agent-build-reuse/cli/internal/cli"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func handleKeygen(args []string, stdout, stderr io.Writer) int {
	priv, pub, err := model.GenerateEd25519Keypair()
	if err != nil {
		fmt.Fprintln(stderr, "Failed generating Ed25519 keypair:", err)
		return 1
	}
	if cli.HasFlag(args, "--json") {
		out := map[string]string{
			"algorithm":  "ed25519",
			"privateKey": priv,
			"publicKey":  pub,
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	fmt.Fprintf(stdout, "# Store private key ONLY on coding-agent producers (secret):\n")
	fmt.Fprintf(stdout, "AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY=%s\n\n", priv)
	fmt.Fprintf(stdout, "# Safe to commit in repo vars / CI workflows / Cloud Run server (public, fork-safe):\n")
	fmt.Fprintf(stdout, "AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY=%s\n", pub)
	return 0
}
