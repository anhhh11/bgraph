package selector_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/golang"
	"github.com/qxbao/bgraph/internal/eco/node"
	"github.com/qxbao/bgraph/internal/eco/python"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/selector"
	"github.com/qxbao/bgraph/internal/tree"
)

func selectPolyglot(base, head map[string]string, changed ...selector.Changed) model.Selection {
	return selector.Select(context.Background(), selector.Input{
		Base:     "b",
		Head:     "h",
		BaseTree: tree.NewMapTree(base),
		HeadTree: tree.NewMapTree(head),
		Changed:  changed,
		Ecos:     []eco.Ecosystem{golang.New(nil), node.New(nil), python.New(nil)},
		Scanner:  scancache.New(),
	})
}

func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func unitList(sel model.Selection) []string {
	var out []string
	for _, t := range sel.Tests {
		out = append(out, t.Unit)
	}
	slices.Sort(out)
	return out
}

func TestMicroscopeProtoCrossEcosystemAndEarlyCutoff(t *testing.T) {
	protoBase := `syntax = "proto3";
package shop;

// Order message
message Order {
  string id = 1;
}

message Health {
  string status = 1;
}
`
	base := map[string]string{
		"proto/order.proto":                protoBase,
		"services/go.mod":                  "module example.com/svc\n\ngo 1.25\n",
		"services/order/server.go":         "package order\ntype Handler struct{}\nfunc Handle(o Order) string { return o.ID }\n",
		"services/order/server_test.go":    "package order\nimport \"testing\"\nfunc TestOrder(t *testing.T) {}\n",
		"services/health/health.go":        "package health\nfunc Check(h Health) string { return h.Status }\n",
		"services/health/health_test.go":   "package health\nimport \"testing\"\nfunc TestHealth(t *testing.T) {}\n",
		"services/billing/billing.go":      "package billing\nfunc Charge() int { return 1 }\n",
		"services/billing/billing_test.go": "package billing\nimport \"testing\"\nfunc TestBilling(t *testing.T) {}\n",
		"web/package.json":                 `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`,
		"web/src/order_client.ts":          "export interface Order { id: string }\nexport const sendOrder = (o: Order) => o.id\n",
		"web/src/order_client.test.ts":     "import { sendOrder } from './order_client'\nconsole.log(sendOrder)\n",
		"web/src/unrelated.ts":             "export const x = 1\n",
		"web/src/unrelated.test.ts":        "import { x } from './unrelated'\nconsole.log(x)\n",
	}

	// 1. Semantic edit to message Order selects Go order server + TS order client tests, skipping health + billing + unrelated TS!
	headSem := copyMap(base)
	headSem["proto/order.proto"] = strings.Replace(protoBase, "string id = 1;", "string id = 1;\n  int64 total = 2;", 1)
	sel := selectPolyglot(base, headSem, selector.Changed{Path: "proto/order.proto", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if sel.Scope != model.TierGraph {
		t.Fatalf("expected TierGraph, got scope=%s widening=%+v", sel.Scope, sel.Widening)
	}
	want := []string{"go:services/order", "web/src/order_client.test.ts"}
	if got := unitList(sel); !slices.Equal(got, want) {
		t.Fatalf("proto Order edit selected %v, want %v", got, want)
	}

	// 2. Comment-only edit to proto/order.proto selects 0 tests (TierNone early cutoff)!
	headCom := copyMap(base)
	headCom["proto/order.proto"] = strings.Replace(protoBase, "// Order message", "// Updated Order docs only", 1)
	selCom := selectPolyglot(base, headCom, selector.Changed{Path: "proto/order.proto", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selCom.Scope != model.TierNone || len(selCom.Tests) != 0 {
		t.Fatalf("comment-only proto edit should select 0 tests, got scope=%s tests=%v widening=%+v", selCom.Scope, unitList(selCom), selCom.Widening)
	}

	// 3. Syntax error in proto/order.proto fails closed with schema_contract_widened (TierFull)!
	headBad := copyMap(base)
	headBad["proto/order.proto"] = "message Order { string id = 1;\n"
	selBad := selectPolyglot(base, headBad, selector.Changed{Path: "proto/order.proto", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selBad.Scope != model.TierFull || !slices.ContainsFunc(selBad.Widening, func(w model.Widening) bool {
		return w.Reason == model.ReasonSchemaContractWidened
	}) {
		t.Fatalf("malformed proto must widen with schema_contract_widened, got scope=%s widening=%+v", selBad.Scope, selBad.Widening)
	}

	// 4. Semantic edit to an unmatched proto symbol fails closed with schema_contract_widened (TierFull)!
	headUnmatched := copyMap(base)
	headUnmatched["proto/order.proto"] = protoBase + "\nmessage GhostUnmatched { string x = 1; }\n"
	selUnm := selectPolyglot(base, headUnmatched, selector.Changed{Path: "proto/order.proto", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selUnm.Scope != model.TierFull || !slices.ContainsFunc(selUnm.Widening, func(w model.Widening) bool {
		return w.Reason == model.ReasonSchemaContractWidened && strings.Contains(w.Detail, "GhostUnmatched")
	}) {
		t.Fatalf("unmatched proto symbol must widen fail-closed, got scope=%s widening=%+v", selUnm.Scope, selUnm.Widening)
	}

	// 5. Fail-closed fixture reader: even on a comment-only .proto edit, a Go test reading proto/order.proto directly STILL runs!
	baseFix := copyMap(base)
	baseFix["services/billing/billing_test.go"] = "package billing\nimport \"testing\"\nfunc TestBilling(t *testing.T) { _ = \"../../proto/order.proto\" }\n"
	headFix := copyMap(baseFix)
	headFix["proto/order.proto"] = strings.Replace(protoBase, "// Order message", "// Doc tweak", 1)
	selFix := selectPolyglot(baseFix, headFix, selector.Changed{Path: "proto/order.proto", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if !slices.Contains(unitList(selFix), "go:services/billing") {
		t.Fatalf("fixture reader must still run on comment-only proto edit: got %v", unitList(selFix))
	}
}

func TestMicroscopeOpenAPIGraphQLAndSQLCrossEcosystem(t *testing.T) {
	openapiBase := `openapi: "3.0.3"
info:
  title: API
  version: "1.0.0"
paths:
  /orders:
    post:
      operationId: createOrder
      description: Create order
      responses:
        "200":
          description: ok
`
	gqlBase := `"""User profile"""
type UserProfile {
  id: ID!
  email: String!
}
`
	sqlBase := `-- order_ledger schema
CREATE TABLE order_ledger (
  id BIGINT PRIMARY KEY,
  status TEXT NOT NULL
);
`
	base := map[string]string{
		"api/openapi.yaml":            openapiBase,
		"schema/api.graphql":          gqlBase,
		"migrations/001_orders.sql":   sqlBase,
		"backend/go.mod":              "module example.com/be\n\ngo 1.25\n",
		"backend/api/handler.go":      "package api\nfunc CreateOrder() {}\n",
		"backend/api/handler_test.go": "package api\nimport \"testing\"\nfunc TestAPI(t *testing.T) {}\n",
		"backend/repo/store.go":       "package repo\nconst q = \"SELECT id FROM order_ledger\"\n",
		"backend/repo/store_test.go":  "package repo\nimport \"testing\"\nfunc TestStore(t *testing.T) {}\n",
		"backend/other/other.go":      "package other\nfunc Ping() {}\n",
		"backend/other/other_test.go": "package other\nimport \"testing\"\nfunc TestOther(t *testing.T) {}\n",
		"web/package.json":            `{"name":"web","devDependencies":{"vitest":"^1.0.0"}}`,
		"web/src/api.ts":              "export async function createOrder() { return fetch('/orders') }\n",
		"web/src/api.test.ts":         "import { createOrder } from './api'\nconsole.log(createOrder)\n",
		"web/src/profile.ts":          "export interface UserProfile { id: string; email: string }\n",
		"web/src/profile.test.ts":     "import type { UserProfile } from './profile'\nconst u: UserProfile = {id:'1',email:'a'}\nconsole.log(u)\n",
		"py/pyproject.toml":           "[project]\nname = \"svc\"\nversion = \"1\"\n",
		"py/svc/__init__.py":          "",
		"py/svc/profile.py":           "class UserProfile:\n    pass\n",
		"py/svc/orders_repo.py":       "SQL = 'SELECT * FROM order_ledger'\n",
		"py/tests/test_profile.py":    "from svc.profile import UserProfile\ndef test_p(): assert UserProfile\n",
		"py/tests/test_orders.py":     "from svc.orders_repo import SQL\ndef test_o(): assert SQL\n",
		"py/tests/test_unrelated.py":  "def test_u(): assert True\n",
	}

	// 1. OpenAPI semantic edit to createOrder -> Go api + TS api tests ONLY!
	headOA := copyMap(base)
	headOA["api/openapi.yaml"] = strings.Replace(openapiBase, `"200":`, `"201":`, 1)
	selOA := selectPolyglot(base, headOA, selector.Changed{Path: "api/openapi.yaml", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if want := []string{"go:backend/api", "web/src/api.test.ts"}; !slices.Equal(unitList(selOA), want) {
		t.Fatalf("OpenAPI createOrder edit = %v, want %v (scope=%s widening=%+v)", unitList(selOA), want, selOA.Scope, selOA.Widening)
	}
	// OpenAPI description-only edit -> 0 tests!
	headOADoc := copyMap(base)
	headOADoc["api/openapi.yaml"] = strings.Replace(openapiBase, "Create order", "Create order v2 docs", 1)
	selOADoc := selectPolyglot(base, headOADoc, selector.Changed{Path: "api/openapi.yaml", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selOADoc.Scope != model.TierNone || len(selOADoc.Tests) != 0 {
		t.Fatalf("OpenAPI doc-only edit should select 0 tests, got %v", unitList(selOADoc))
	}

	// 2. GraphQL edit to UserProfile -> TS profile + Python profile tests ONLY!
	headGQL := copyMap(base)
	headGQL["schema/api.graphql"] = strings.Replace(gqlBase, "email: String!", "email: String!\n  role: String!", 1)
	selGQL := selectPolyglot(base, headGQL, selector.Changed{Path: "schema/api.graphql", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if want := []string{"py/tests/test_profile.py", "web/src/profile.test.ts"}; !slices.Equal(unitList(selGQL), want) {
		t.Fatalf("GraphQL UserProfile edit = %v, want %v (scope=%s widening=%+v)", unitList(selGQL), want, selGQL.Scope, selGQL.Widening)
	}
	// GraphQL description-only edit -> 0 tests!
	headGQLDoc := copyMap(base)
	headGQLDoc["schema/api.graphql"] = strings.Replace(gqlBase, "User profile", "Updated User profile doc", 1)
	selGQLDoc := selectPolyglot(base, headGQLDoc, selector.Changed{Path: "schema/api.graphql", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selGQLDoc.Scope != model.TierNone || len(selGQLDoc.Tests) != 0 {
		t.Fatalf("GraphQL doc-only edit should select 0 tests, got %v", unitList(selGQLDoc))
	}

	// 3. SQL edit to orders table -> Go repo + Python orders tests ONLY!
	headSQL := copyMap(base)
	headSQL["migrations/001_orders.sql"] = strings.Replace(sqlBase, "status TEXT NOT NULL", "status TEXT NOT NULL,\n  currency TEXT", 1)
	selSQL := selectPolyglot(base, headSQL, selector.Changed{Path: "migrations/001_orders.sql", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if want := []string{"go:backend/repo", "py/tests/test_orders.py"}; !slices.Equal(unitList(selSQL), want) {
		t.Fatalf("SQL orders edit = %v, want %v (scope=%s widening=%+v)", unitList(selSQL), want, selSQL.Scope, selSQL.Widening)
	}
	// SQL comment-only edit -> 0 tests!
	headSQLDoc := copyMap(base)
	headSQLDoc["migrations/001_orders.sql"] = strings.Replace(sqlBase, "-- order_ledger schema", "-- updated SQL comment", 1)
	selSQLDoc := selectPolyglot(base, headSQLDoc, selector.Changed{Path: "migrations/001_orders.sql", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selSQLDoc.Scope != model.TierNone || len(selSQLDoc.Tests) != 0 {
		t.Fatalf("SQL comment-only edit should select 0 tests, got %v", unitList(selSQLDoc))
	}

	// 4. Dynamic SQL fails closed with schema_contract_widened!
	headSQLDyn := copyMap(base)
	headSQLDyn["migrations/001_orders.sql"] = sqlBase + "\nEXECUTE 'ALTER TABLE order_ledger ADD COLUMN x INT';\n"
	selSQLDyn := selectPolyglot(base, headSQLDyn, selector.Changed{Path: "migrations/001_orders.sql", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selSQLDyn.Scope != model.TierFull || !slices.ContainsFunc(selSQLDyn.Widening, func(w model.Widening) bool {
		return w.Reason == model.ReasonSchemaContractWidened
	}) {
		t.Fatalf("dynamic SQL must widen with schema_contract_widened, got scope=%s widening=%+v", selSQLDyn.Scope, selSQLDyn.Widening)
	}

	// 5. Transitive spec-to-spec import with zero real code consumers must fail closed (schema_contract_widened).
	orphanBase := copyMap(base)
	orphanBase["proto/common.proto"] = "syntax = \"proto3\";\npackage common;\nmessage Money { int64 units = 1; }\n"
	orphanBase["proto/orphan.proto"] = "syntax = \"proto3\";\npackage orphan;\nimport \"common.proto\";\nmessage UnusedBill { common.Money total = 1; }\n"
	orphanHead := copyMap(orphanBase)
	orphanHead["proto/common.proto"] = "syntax = \"proto3\";\npackage common;\nmessage Money { int64 units = 1; string currency = 2; }\n"
	selOrphan := selectPolyglot(orphanBase, orphanHead, selector.Changed{Path: "proto/common.proto", Status: 'M', OldMode: "100644", NewMode: "100644"})
	if selOrphan.Scope != model.TierFull || !slices.ContainsFunc(selOrphan.Widening, func(w model.Widening) bool {
		return w.Reason == model.ReasonSchemaContractWidened
	}) {
		t.Fatalf("spec-only dependent chain with zero real consumers must widen, got scope=%s widening=%+v", selOrphan.Scope, selOrphan.Widening)
	}
}
