package architecture

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The driver is isolated in the SQL adapter; other engine files use the standard
// library. The command may import the engine; reverse imports are prohibited.
func TestArchitecture(t *testing.T) {
	root := filepath.Join("..", "..")
	packageLines := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "bin") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := strings.Count(string(raw), "\n")
		if lines > 1000 {
			t.Errorf("%s exceeds 1000 lines", path)
		}
		packageLines[filepath.Dir(path)] += lines
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		tree, err := parser.ParseFile(token.NewFileSet(), path, raw, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range tree.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			module := "forge.superjackfruit.com/SuperJackfruitLabs/superbench/"
			rel, _ := filepath.Rel(root, filepath.Dir(path))
			rel = filepath.ToSlash(rel)
			edges := map[string][]string{
				"internal/registeredinspection":        {"internal/payloadpolicy", "internal/registeredinspection/layout"},
				"internal/registeredinspection/layout": {"internal/payloadpolicy"},
				"internal/localprep":                   {"internal/benchstate", "internal/statestore", "internal/statepath", "internal/model", "internal/prepinput", "internal/cachepolicy", "internal/execution", "internal/gitcontrol", "internal/setup"},
				"internal/crosshostflow":               {"internal/freshtree", "internal/bench", "internal/benchstate", "internal/crosshost", "internal/execution", "internal/gitcontrol", "internal/handoffguard", "internal/handoffjournal", "internal/hostidentity", "internal/model", "internal/quotapolicy", "internal/repository", "internal/workspace", "internal/workspacepolicy", "internal/workspacerepair", "internal/worktreetransfer"},
				"internal/handoffguard":                {"internal/handoffjournal", "internal/hostidentity", "internal/crosshost", "internal/model"},
				"internal/workspacematerialize":        {"internal/workspaceplan", "internal/creation", "internal/model", "internal/repository"},
				"internal/handoffjournal":              {"internal/crosshost", "internal/quotapolicy"},
				"internal/crosshost":                   {"internal/model"},
				"internal/lowerfixture":                {"internal/storagecustody"}, // Fixture-only helpers, tag freshstoragefixture.
				"internal/projectscan":                 {"internal/allocationledger", "internal/quotaleaf", "internal/storagecustody"},
				"internal/confinefixture":              {"internal/hoststorage", "internal/payloadexec", "internal/projectscan", "internal/quotaleaf"}, // Fixture-only, tag freshstoragefixture.
				"internal/workspaceinit":               {"internal/model", "internal/workspace"},
				"internal/controlcontext":              {"internal/benchstate", "internal/statestore", "internal/execution", "internal/gitcontrol", "internal/operationcontrol"},
				"internal/bench":                       {"internal/payloadfetch", "internal/workspacebootstrap", "internal/localprep", "internal/handoffjournal", "internal/controlcontext", "internal/operationcancel", "internal/operationcontrol", "internal/workspaceinit", "internal/runprotection", "internal/workspacerepair", "internal/workspacearchive", "internal/stageexec", "internal/workspaceprep", "internal/workspace", "internal/benchstate", "internal/statestore", "internal/statepath", "internal/gitcontrol", "internal/quotapolicy", "internal/cachepolicy", "internal/archivepolicy", "internal/model", "internal/creation", "internal/repository", "internal/output", "internal/execution", "internal/setup", "internal/hoststorage", "internal/reap", "internal/history", "internal/retention"},
				"internal/workspacerepair":             {"internal/operationcontrol", "internal/transferguard", "internal/benchstate", "internal/execution", "internal/gitcontrol", "internal/history", "internal/initrepair", "internal/model", "internal/reap", "internal/retention", "internal/statepath", "internal/workspace", "internal/workspaceprep"},
				"internal/workspacearchive":            {"internal/freshtree", "internal/operationcontrol", "internal/hoststorage", "internal/reftransfer", "internal/worktreetransfer", "internal/workspacepolicy", "internal/workspace", "internal/benchstate", "internal/statepath", "internal/checkpointset", "internal/archivepolicy", "internal/model", "internal/reap", "internal/repository", "internal/setup"},
				"internal/freshtree":                   {"internal/payloadcache", "internal/payloadstore", "internal/cachepolicy", "internal/gitcontrol", "internal/model", "internal/payloadgit", "internal/payloadlaunch", "internal/payloadpolicy", "internal/payloadstage", "internal/prepinput", "internal/registeredinspection", "internal/serviceidentity", "internal/setup", "internal/stageexec"}, // The daemon's only route into a payload-private tree.
				"internal/freshtree/freshtreetest":     {"internal/model"},                                                                                                                                                                                                                                                                                                                                 // Test-only registration writer.
				"internal/memberinspect":               {"internal/freshtree", "internal/gitcontrol", "internal/model", "internal/workspacematerialize", "internal/workspacepolicy"},
				"internal/payloadfetch":                {"internal/execution", "internal/freshtree", "internal/gitcontrol", "internal/model", "internal/output", "internal/payloadcache", "internal/payloadlaunch", "internal/payloadstore", "internal/repository", "internal/serviceidentity", "internal/setup"}, // The daemon's side of the shared package store.
				"internal/workspaceprep":               {"internal/payloadfetch", "internal/payloadcache", "internal/freshtree", "internal/finiteio", "internal/payloadstage", "internal/operationcontrol", "internal/reftransfer", "internal/prepinput", "internal/prepproof", "internal/transferguard", "internal/retention", "internal/reap", "internal/benchstate", "internal/cachepolicy", "internal/execution", "internal/history", "internal/model", "internal/output", "internal/setup", "internal/stageexec", "internal/statepath", "internal/workspace"},
				"internal/workspacecopy":               {"internal/model"},
				"internal/prepinput":                   {"internal/setup"},
				"internal/prepproof":                   {"internal/model", "internal/history"},
				"internal/transferguard":               {"internal/handoffguard", "internal/setup", "internal/model", "internal/reftransfer", "internal/worktreetransfer", "internal/hoststorage", "internal/repository"},
				"internal/runprotection":               {"internal/model", "internal/operationcontrol"},
				"internal/initrepair":                  {"internal/repaircontrol", "internal/operationcontrol"},
				"internal/repaircontrol":               {"internal/statestore", "internal/operationcontrol"},
				"internal/storageproof":                {"internal/quotahelper", "internal/allocationledger", "internal/storagecustody"},
				"internal/allocationledger":            {"internal/quotapolicy"},
				"internal/freshcleanup":                {"internal/payloadpolicy", "internal/quotaoperation", "internal/reap"},
				"internal/cleanworker":                 {"internal/payloadconfine", "internal/reap"}, // The unprivileged worker: frames, self-checks, owner-only deletion.
				"internal/freshliveness":               {},                                           // Root's cgroup and /proc view of a bench in use; no authority.
				"internal/freshretirement":             {"internal/allocationledger", "internal/hoststorage", "internal/storagecustody", "internal/storageproof"},
				"internal/freshrecovery":               {"internal/freshgeneration", "internal/quotaleaf", "internal/cleanworker", "internal/freshliveness", "internal/freshcleanup", "internal/quotahelper", "internal/freshretirement", "internal/gitcontrol", "internal/hoststorage", "internal/payloadbootstrap", "internal/payloadpolicy", "internal/retainedfile", "internal/storagecustody"},
				"internal/freshrecovery/fixture":       {"internal/allocationledger", "internal/model", "internal/workspacebootstrap", "internal/cleanworker", "internal/freshcleanup", "internal/freshrecovery", "internal/freshretirement", "internal/hoststorage", "internal/payloadbootstrap", "internal/payloadexec", "internal/quotahelper", "internal/quotaoperation", "internal/quotaoperationcontrol", "internal/quotaoperationjournal", "internal/retainedfile", "internal/lowerfixture", "internal/repository"},
				"internal/hoststorage":                 {"internal/quotaleaf", "internal/allocationledger", "internal/quotaoperationjournal", "internal/storagecustody", "internal/quotapolicy", "internal/storageproof", "internal/hostlayout", "internal/hostpolicy", "internal/quotahelper", "internal/model", "internal/output"},
				"internal/payloadcache":                {"internal/cachepolicy", "internal/payloadpolicy"},
				"internal/workspacebootstrap":          {"internal/hoststorage", "internal/model", "internal/operationcontrol", "internal/payloadbootstrap", "internal/quotahelper", "internal/serviceidentity", "internal/workspacecopy", "internal/workspacepolicy"},
				"internal/childlog":                    {}, // Reads a child test log; no authority.
				"internal/freshgeneration":             {}, // Names a key's generations; no authority.
				"internal/payloadbootstrap":            {"internal/freshgeneration", "internal/freshretirement", "internal/quotaoperationcontrol", "internal/execution", "internal/gitcontrol", "internal/hoststorage", "internal/payloadexec", "internal/quotahelper", "internal/quotaoperation", "internal/quotaoperationjournal", "internal/retainedfile", "internal/serviceidentity", "internal/storagecustody", "internal/repository", "internal/workspaceplan"},
				"internal/retainedfile":                {"internal/storagecustody"},
				"internal/payloadpolicy":               {}, // Pure fixed-policy codec; no execution authority.
				"internal/serviceidentity":             {"internal/payloadpolicy"},
				"internal/payloadwire":                 {"internal/gitident", "internal/payloadcache", "internal/payloadstore", "internal/gitpolicy", "internal/registeredinspection"},
				"internal/payloadstore":                {"internal/payloadpolicy"},                                                           // Pure store layout, fetch frame and lockfile policy.
				"internal/payloadinput":                {"internal/finiteio"},                                                                // Sealed memfd stdin leaf; no authority.
				"internal/payloadfill":                 {"internal/payloadpolicy", "internal/payloadstore", "internal/registeredinspection"}, // The helper's store leaf; only payloadexec imports it.
				"internal/payloadexec":                 {"internal/payloadcache", "internal/payloadfill", "internal/payloadstore", "internal/payloadconfine", "internal/payloadinput", "internal/payloadsession", "internal/payloadwire", "internal/registeredinspection", "internal/registeredinspection/layout", "internal/payloadpolicy", "internal/serviceidentity", "internal/gitpolicy"},
				"internal/payloadlaunch":               {"internal/payloadcache", "internal/payloadexec", "internal/execution"},
				"internal/registrationobserve":         {"internal/bench", "internal/gitcontrol", "internal/execution", "internal/localprep", "internal/model", "internal/payloadexec", "internal/payloadpolicy", "internal/serviceidentity", "internal/protocolv2"},
				"internal/stageexec":                   {"internal/execution", "internal/output"},
				"internal/payloadstage":                {"internal/payloadcache", "internal/finiteio", "internal/payloadpolicy", "internal/model", "internal/serviceidentity", "internal/stageexec", "internal/execution", "internal/payloadexec", "internal/payloadlaunch"},
				"internal/payloadgit":                  {"internal/gitpolicy", "internal/model", "internal/serviceidentity", "internal/gitcontrol", "internal/execution", "internal/payloadexec", "internal/payloadlaunch"},
				"internal/quotahelper":                 {"internal/quotapolicy", "internal/quotaoperation", "internal/operationcontrol"},
				"internal/operationcancel":             {"internal/statepath", "internal/statestore", "internal/gitcontrol", "internal/quotahelper", "internal/benchstate", "internal/history", "internal/model", "internal/operationcontrol", "internal/reap", "internal/retention"},
				"internal/operationcontrol":            {"internal/quotaoperation", "internal/history", "internal/model"},
				"internal/benchstate":                  {"internal/benchhistory", "internal/handoffguard", "internal/handoffjournal", "internal/operationcontrol", "internal/reftransfer", "internal/initrepair", "internal/workspacepolicy", "internal/model", "internal/archivepolicy", "internal/history", "internal/quotapolicy", "internal/setup", "internal/remoteschema"},
				"internal/gitcontrol":                  {"internal/operationcontrol", "internal/execution", "internal/gitpolicy"},
				"internal/archivepolicy":               {"internal/gitcontrol", "internal/model", "internal/reap", "internal/repository", "internal/setup"},
				"internal/setup":                       {"internal/gitcontrol", "internal/cachepolicy", "internal/quotapolicy"},
				"internal/mirroradmin":                 {"internal/bench", "internal/gitcontrol", "internal/mirrorstage"},
				"internal/mirrorclonescli":             {"internal/bench", "internal/mirroradmin", "internal/mirrorstage"},
				"internal/mirrorstage":                 {"internal/statepath", "internal/reap"},
				"internal/repository":                  {"internal/operationcontrol", "internal/gitcontrol", "internal/mirrorstage"},
				"internal/autoarchive":                 {"internal/benchhistory", "internal/benchstate", "internal/statestore", "internal/workspacearchive", "internal/bench", "internal/archivepolicy", "internal/model", "internal/repository", "internal/setup"},
				"internal/checkpointset":               {"internal/model", "internal/gitcontrol"},
				"internal/buildinfo":                   {}, // Release version stamp; no dependencies.
				"internal/finiteio":                    {},
				"internal/benchlabels":                 {}, // Label, selector and principal syntax; no authority.
				"internal/protocolv2":                  {"internal/benchlabels", "internal/checkpointset", "internal/model", "internal/finiteio"},
				"internal/workspacepolicy":             {"internal/benchlabels", "internal/execution", "internal/freshgeneration", "internal/checkpointset", "internal/model", "internal/quotapolicy", "internal/repository"},
				"internal/workspace":                   {"internal/freshtree", "internal/memberinspect", "internal/hostidentity", "internal/handoffjournal", "internal/crosshost", "internal/workspacematerialize", "internal/operationcontrol", "internal/workspacecopy", "internal/transferguard", "internal/workspaceplan", "internal/worktreetransfer", "internal/reftransfer", "internal/workspacepolicy", "internal/benchstate", "internal/statepath", "internal/creation", "internal/checkpointset", "internal/model", "internal/quotapolicy", "internal/repository", "internal/setup"},
				"internal/workspaceplan":               {"internal/checkpointset", "internal/model", "internal/quotapolicy", "internal/repository", "internal/setup"},
				"internal/execution":                   {"internal/cachepolicy"},
				"internal/model":                       {"internal/execution", "internal/payloadpolicy"},
				"internal/creation":                    {"internal/operationcontrol", "internal/model", "internal/repository"},
				"internal/client":                      {"internal/protocol", "internal/protocolv2", "internal/remoteproto"},
				"internal/history":                     {"internal/reap"},
				"internal/retention":                   {"internal/history", "internal/reap"},
				"internal/maintenance":                 {"internal/retention", "internal/reap"},
				"internal/workspacereclaim":            {"internal/benchstate", "internal/freshtree", "internal/hoststorage", "internal/initrepair", "internal/model", "internal/operationcontrol", "internal/payloadbootstrap", "internal/quotahelper", "internal/serviceidentity", "internal/workspace", "internal/workspacepolicy"},
				"internal/workspaceidle":               {"internal/benchstate", "internal/freshtree", "internal/model", "internal/workspace", "internal/workspacepolicy"},
				"internal/workspaceops":                {"internal/workspacediscard", "internal/benchstate", "internal/remotestate", "internal/workspaceidle", "internal/workspacereclaim", "internal/finiteio", "internal/payloadstage", "internal/workspaceprep", "internal/bench", "internal/execution", "internal/model", "internal/protocolv2", "internal/workspace", "internal/archivepolicy"},
				"internal/workspaceapi":                {"internal/bench", "internal/model", "internal/protocolv2", "internal/workspacediscard", "internal/workspaceops"},
				"internal/workspacediscard":            {"internal/benchstate", "internal/freshtree", "internal/memberinspect", "internal/model", "internal/repository", "internal/statepath", "internal/workspace"}, // Discard: keep what a reset to the checkpoint removes, then reset.
				"internal/workspacerenew":              {"internal/bench", "internal/benchstate", "internal/model", "internal/operationcontrol", "internal/workspace", "internal/workspaceprep"},                     // Root's successor owner for a stopped workspace.
				"internal/operationreceipts":           {"internal/operationcontrol", "internal/finiteio"},
				"internal/operationbody":               {"internal/protocolv2"},                                                         // Body bound and profile classification only.
				"internal/receiptlookup":               {"internal/operationbody", "internal/operationreceipts", "internal/protocolv2"}, // Read-only historical evidence.
				"internal/service":                     {"internal/activation", "internal/failurelog", "internal/freshreadiness", "internal/scalarapi", "internal/operationbody", "internal/receiptlookup", "internal/registrationobserve", "internal/serviceidentity", "internal/operationreceipts", "internal/operationcontrol", "internal/protocolv2", "internal/workspaceops", "internal/workspaceapi", "internal/autoarchive", "internal/bench", "internal/protocol", "internal/maintenance", "internal/peercred"},
				"internal/workspacetransfer":           {"internal/freshtree", "internal/history", "internal/reap", "internal/retention", "internal/hoststorage", "internal/bench", "internal/benchstate", "internal/execution", "internal/gitcontrol", "internal/model", "internal/quotapolicy", "internal/reftransfer", "internal/repository", "internal/workspace", "internal/workspacepolicy", "internal/workspacerepair", "internal/worktreetransfer"},
				"cmd/bench":                            {"internal/benchhistory", "internal/benchstate", "internal/statestore", "internal/benchlabels", "internal/remotecli", "internal/workspacerenew", "internal/buildinfo", "internal/localprep", "internal/crosshostflow", "internal/crosshost", "internal/handoffjournal", "internal/mirroradmin", "internal/mirrorclonescli", "internal/mirrorstage", "internal/workspacetransfer", "internal/workspacerepair", "internal/workspaceprep", "internal/protocolv2", "internal/workspaceops", "internal/workspaceapi", "internal/workspacearchive", "internal/autoarchive", "internal/bench", "internal/client", "internal/protocol", "internal/reap", "internal/retention", "internal/history", "internal/maintenance"},
				"cmd/benchd":                           {"internal/activation", "internal/buildinfo", "internal/bench", "internal/remoteaccess", "internal/service"},
				"internal/activation":                  {}, // Root-owned switch file reader; no other authority.
				"internal/freshreadiness":              {"internal/hoststorage", "internal/quotahelper", "internal/serviceidentity"},
				"internal/scalarapi":                   {"internal/bench"},
				"internal/failurelog":                  {"internal/protocol", "internal/protocolv2"},
				"cmd/bench-payload":                    {"internal/payloadexec"},
				"cmd/bench-quota":                      {"internal/projectscan", "internal/cleanworker", "internal/freshrecovery", "internal/payloadbootstrap", "internal/hoststorage", "internal/quotahelper", "internal/quotaoperation", "internal/quotaoperationcontrol"},

				"internal/quotaoperationjournal":   {"internal/quotaoperation"},
				"internal/quotaoperationcontrol":   {"internal/hoststorage", "internal/quotaoperationjournal", "internal/payloadexec", "internal/serviceidentity", "internal/storagebootstrap", "internal/storagecustody"},
				"internal/storagebootstrap":        {"internal/hoststorage", "internal/quotaoperationjournal", "internal/storagecustody"},
				"internal/peercred":                {}, // Kernel peer credential lookup; no other authority.
				"internal/gitident":                {}, // A session's git identity variables and their value rule.
				"internal/remoteschema":            {"internal/model"},
				"internal/benchhistory":            {"internal/model"},
				"internal/remoteca":                {"internal/benchlabels"}, // benchd's SSH CA and host key; with remotessh and remoterelay, the only x/crypto/ssh users.
				"internal/remotestate":             {"internal/bench", "internal/benchstate", "internal/execution", "internal/model", "internal/operationcontrol", "internal/payloadpolicy", "internal/remoteca", "internal/remotegrant", "internal/remotepolicy", "internal/remoteschema", "internal/workspaceprep"},
				"internal/remotestateit":           {},                                                                   // Test-only: remotestate black-box tests.
				"internal/workspacediscardit":      {},                                                                   // Test-only: discard through the socket.
				"internal/remotelimit":             {},                                                                   // Per-source failed-authentication limits; pure, no authority.
				"internal/remotesftp":              {},                                                                   // SFTP confined to one os.Root; no other authority.
				"internal/remotepolicy":            {"internal/activation", "internal/benchlabels", "internal/remoteca"}, // Coordinator ceilings; InCeiling is the one ceiling check.
				"internal/remotegrant":             {"internal/benchlabels", "internal/remotepolicy"},                    // The grant store; Grant.Covers is the one grant check.
				"internal/websession":              {"internal/remotegrant"},                                             // Web sessions and one-time key login codes, in memory.
				"internal/remoteoidc":              {"internal/benchlabels", "internal/remotepolicy"},                    // OIDC token verification on the standard library; no grant authority.
				"cmd/bench-sftp":                   {"internal/remotesftp"},
				"cmd/bench-web":                    {"internal/activation", "internal/webfront", "internal/webserver", "internal/webstream"},
				"internal/webfront":                {"internal/activation", "internal/webdoor", "internal/webproto", "internal/webserver"}, // A workspace front: config, host sessions, routing.
				"internal/webserver":               {"internal/activation", "internal/webproto", "internal/webreach", "internal/webseal", "internal/webui"},
				"internal/webstream":               {"internal/webproto", "internal/webserver"},
				"internal/webseal":                 {},                       // Seals cookie values under an in-memory key.
				"internal/termmirror":              {},                       // The per-bench terminal mirror: ring, watchers, last write; in memory.
				"internal/webserverit":             {},                       // Test-only: webserver black-box tests.
				"internal/webreach":                {},                       // bench-web's public reach: ACME (x/crypto/acme below) and the proxy's forwarded address.
				"internal/webui":                   {},                       // The built page app, embedded, and the frame of bench-web's own pages.
				"internal/remoteproto":             {"internal/benchlabels"}, // Wire types for /v2/remote/*; no authority.
				"internal/webproto":                {"internal/benchlabels"}, // Wire types for /v2/web/*; no authority.
				"internal/webdoor":                 {"internal/webproto"},    // A workspace front's pinned SSH client to the hosts' relay doors; x/crypto/ssh below.
				"internal/webapi":                  {"internal/bench", "internal/benchstate", "internal/remoteca", "internal/remotegrant", "internal/remotelimit", "internal/remoteoidc", "internal/remotepolicy", "internal/remoteproto", "internal/remoteschema", "internal/remotessh", "internal/remotestate", "internal/termmirror", "internal/webproto", "internal/webread", "internal/websession"},
				"internal/webread":                 {"internal/bench", "internal/benchhistory", "internal/benchstate", "internal/history", "internal/model", "internal/remoteca", "internal/remotegrant", "internal/remotepolicy", "internal/remotessh", "internal/remotestate", "internal/statestore", "internal/webproto"},
				"internal/remoteapi":               {"internal/bench", "internal/remoteca", "internal/remotegrant", "internal/remoteoidc", "internal/remotepolicy", "internal/remoteproto", "internal/remoteschema", "internal/remotestate"},
				"internal/remotecli":               {"internal/client", "internal/remoteproto"},
				"internal/payloadsession":          {"internal/gitident", "internal/payloadconfine", "internal/payloadpolicy", "internal/payloadwire", "internal/registeredinspection"},                                                                                                                                                                                                                                                                                     // Session-mode leaves of the fixed helper.
				"internal/remotessh":               {"internal/gitident", "internal/remoteca", "internal/remotelimit", "internal/remotepolicy", "internal/remoteproto", "internal/remoteschema", "internal/remotestate", "internal/termmirror"},                                                                                                                                                                                                                             // The SSH door; x/crypto/ssh below.
				"internal/remoterelay":             {"internal/remotelimit", "internal/remotepolicy", "internal/remoteschema", "internal/webproto"},                                                                                                                                                                                                                                                                                                                         // The door's relay path; x/crypto/ssh below.
				"internal/remotessh/remotesshtest": {"internal/remotesftp", "internal/remotessh", "internal/remotestate"},                                                                                                                                                                                                                                                                                                                                                   // Test-only launcher.
				"internal/remotesshit":             {"internal/remoteca", "internal/remoteproto", "internal/remoteschema", "internal/remotessh", "internal/remotessh/remotesshtest", "internal/remotestate", "internal/termmirror"},                                                                                                                                                                                                                                         // Test-only: remotessh black-box tests.
				"internal/remoteaccessit":          {},                                                                                                                                                                                                                                                                                                                                                                                                                      // Test-only: remote access's root fixtures.
				"internal/remoteaccess":            {"internal/activation", "internal/bench", "internal/benchstate", "internal/output", "internal/remoteapi", "internal/remoteca", "internal/remotegrant", "internal/remotehost", "internal/remoteoidc", "internal/remotelimit", "internal/remotepolicy", "internal/remoteproto", "internal/remoterelay", "internal/remotesession", "internal/remotessh", "internal/remotestate", "internal/termmirror", "internal/webapi"}, // Composition: listener lifecycle and routes.
				"internal/remotesession":           {"internal/execution", "internal/gitident", "internal/payloadexec", "internal/payloadwire", "internal/remotessh", "internal/remotestate", "internal/serviceidentity"},
				"internal/remotehost":              {"internal/bench"},
			}
			allowed := !strings.Contains(strings.Split(p, "/")[0], ".")
			for _, target := range edges[rel] {
				if p == module+target {
					allowed = true
				}
			}
			if p == "modernc.org/sqlite" && (rel == "internal/statestore" && filepath.Base(path) == "sqlite.go" || rel == "internal/operationreceipts" && filepath.Base(path) == "receipts.go" || rel == "internal/quotaoperationjournal" && filepath.Base(path) == "store.go") {
				allowed = true
			}
			// x/crypto/ssh: the CA, the door, the door's relay path and the
			// front's client to it only.
			if p == "golang.org/x/crypto/ssh" && (rel == "internal/remoteca" || rel == "internal/remotessh" || rel == "internal/remoterelay" || rel == "internal/webdoor") {
				allowed = true
			}
			// bench-web's own certificate (TLS-ALPN-01): only internal/webreach.
			if (p == "golang.org/x/crypto/acme" || p == "golang.org/x/crypto/acme/autocert") && rel == "internal/webreach" {
				allowed = true
			}
			// pkg/sftp stays out of the privileged helper: it runs only in
			// bench-sftp, after the drop to the payload account.
			if p == "github.com/pkg/sftp" && rel == "internal/remotesftp" {
				allowed = true
			}
			if p == "github.com/pelletier/go-toml/v2" && rel == "internal/setup" && filepath.Base(path) == "config.go" {
				allowed = true
			}
			if p == "golang.org/x/sys/unix" && (rel == "internal/peercred" && filepath.Base(path) == "peer_darwin.go" || rel == "internal/retainedfile" && filepath.Base(path) == "publish_linux.go" || rel == "internal/freshretirement" && filepath.Base(path) == "retire_linux.go" || rel == "internal/cleanworker" && filepath.Base(path) == "purge_linux.go" || rel == "internal/freshliveness" && (filepath.Base(path) == "liveness_linux.go" || filepath.Base(path) == "adapter_unix.go") || rel == "internal/freshrecovery" && strings.HasSuffix(path, "_linux.go") || rel == "internal/remotehost" && filepath.Base(path) == "listen_linux.go") {
				allowed = true
			}
			if !allowed {
				t.Errorf("%s: forbidden runtime dependency %s", path, p)
			}

		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for p, n := range packageLines {
		if n > 4000 {
			t.Errorf("package %s exceeds 4000 lines", p)
		}
	}
}
