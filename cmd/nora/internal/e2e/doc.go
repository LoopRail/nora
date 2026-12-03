// Package e2e holds the end-to-end tests of the nora command line. Every test here
// drives the real command tree (internal/cli) the way an operator would, against
// miniredis, in-process fakes of Blnk, Vault, Infisical and the Solana/Stellar nodes,
// a real local EVM chain (Anvil), and, behind NORA_LIVE=1, the real public networks.
//
//	e2e_test.go                 the indexer command against fake chain nodes
//	wallet_test.go ledger_test.go chains_test.go watch_test.go secrets_test.go
//	                            one file per command
//	devchain_test.go            starts Anvil, deploys contracts, sends real transactions
//	realchain_*_test.go         the EVM indexer on a real chain
//	live_test.go                replays real transfers from the public chains
package e2e
