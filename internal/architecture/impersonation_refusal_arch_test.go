// impersonation_refusal_arch_test.go — the route policy says everywhere an impersonation
// session is refused, commands and domain rules included.
package architecture_test

import (
	"go/ast"
	"go/constant"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/leadkart/leadkart-go/internal/common/authn"
)

// impersonationRefusedInSomeCases are the routes that reach a rule refusing an impersonation
// session for SOME requests only, so the route stays open and unflagged.
var impersonationRefusedInSomeCases = map[string]string{
	"GET /api/v1/email-change-requests":             "lists the requests; the rule only drops the ones the caller could decide",
	"GET /api/v1/email-change-requests/{requestId}": "shows one; the rule only decides whether a company approver sees it",
	"GET /api/v1/home/summary":                      "the rules only say which queue widgets are filled",
	"GET /api/v1/orders/approvals":                  "lists; the rule only says which rows the caller may decide",
	"GET /api/v1/orders/approvals/{approvalId}":     "shows one; the rule only says whether the caller may decide it",
	"GET /api/v1/permission-requests":               "lists; the rule only drops the ones the caller could decide",
	"GET /api/v1/permission-requests/{requestId}":   "shows one; the rule only says what the caller may do with it",
}

// impersonationReadsThatDoNotAnswer are the functions that read whether the caller is an
// impersonation session and return no impersonation error: each either narrows what the
// session sees or does, or carries the fact on. A new reader is decided here: a refusal of a
// whole route belongs in authn.impersonationRefusedRoutes as well.
var impersonationReadsThatDoNotAnswer = map[string]string{
	"(*github.com/leadkart/leadkart-go/internal/identity/app/jwt.Issuer).Issue":                               "writes the actor claim",
	"(*github.com/leadkart/leadkart-go/internal/identity/app/jwt.Issuer).Verify":                              "reads the actor claim back",
	"github.com/leadkart/leadkart-go/internal/identity/app/query.AuthorityFrom":                               "carries the fact into the actor",
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority.NewActor":                             "refuses an impersonation actor claiming platform authority, not a request",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).IsImpersonation":              "the accessor",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).ActsAsMemberOf":               "attributes the act to the operator instead of a member",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).NeedsFreshFacts":              "the session has no membership to re-read",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).DecidesWholeTenant":           "narrows the approver queue",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayDecideAny":                 "says whether approval queues are shown",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayDecideEmailChangesAsStaff": "the platform queue, whose routes are all refused",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayManageRolesIn":             "widens: the session manages the impersonated company's roles",
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayConferManaged":             "refuses the platform's managed role names only, a value in an otherwise open request",
	"github.com/leadkart/leadkart-go/internal/identity/ports.handleGetCapabilities":                           "describes the session",
	"github.com/leadkart/leadkart-go/internal/identity/ports.handleSwitchCompany":                             "its route is refused",
	"github.com/leadkart/leadkart-go/internal/identity/ports.signedInSession":                                 "the signed-in MFA routes, all refused",
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.handleCreateGSTRate":                      "records the operator",
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.handlePatchGSTRate":                       "records the operator",
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.handlePatchSettings":                      "records the operator",
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.scheduleActor":                            "records the operator",
	"github.com/leadkart/leadkart-go/internal/home/ports.callerOf":                                            "carries the fact into the query",
	"github.com/leadkart/leadkart-go/internal/home/ports.handleSummary":                                       "no stored layout for the session",
	"(github.com/leadkart/leadkart-go/internal/home/app/query.Caller).DecidesOrders":                          "an empty order queue",
	"github.com/leadkart/leadkart-go/internal/host/bridges.approvalCaller":                                    "carries the fact into the orders caller",
	"github.com/leadkart/leadkart-go/internal/orders/ports.CallerOf":                                          "carries the fact into the orders caller",
	"github.com/leadkart/leadkart-go/internal/orders/ports.setTargetsCommand":                                 "records the operator",
	"(github.com/leadkart/leadkart-go/internal/orders/domain/approval.DecisionFacts).Decider":                 "carries the fact into the decision, which refuses",
	"(github.com/leadkart/leadkart-go/internal/orders/domain/approval.DecisionFacts).DecideBox":               "an empty decide box",
}

// impersonationFacts is what the gate learns from the typed packages.
type impersonationFacts struct {
	// refs maps a function to the functions its body names (calls and method values alike).
	refs map[string][]string
	// refuses holds the functions that return an impersonation refusal.
	refuses map[string]bool
	// reads holds the functions that read the impersonation fact and return no refusal.
	reads map[string]bool
	// routes maps a registered /api/v1 pattern to the functions its registration names.
	routes map[string][]string
}

// middlewarePackage reports the packages that ARE the route policy and the token's own
// plumbing: they read the fact on every request and are not rules behind a route.
func middlewarePackage(p string) bool {
	return strings.HasSuffix(p, "/common/authn") || strings.HasSuffix(p, "/common/tokenclaims")
}

func isRefusalSentinel(o types.Object) bool {
	v, ok := o.(*types.Var)
	if !ok || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() {
		return false
	}
	p := v.Pkg().Path()
	return (v.Name() == "ErrImpersonationNotAllowed" && strings.HasSuffix(p, "/identity/domain/authority")) ||
		(v.Name() == "ErrImpersonation" && strings.HasSuffix(p, "/orders/domain/approval"))
}

// isImpersonationFact reports a field or method that says the caller is impersonating.
func isImpersonationFact(o types.Object) bool {
	if o == nil || o.Pkg() == nil || !strings.HasPrefix(o.Pkg().Path(), "github.com/leadkart/") {
		return false
	}
	switch v := o.(type) {
	case *types.Func:
		return v.Name() == "IsImpersonation"
	case *types.Var:
		if !v.IsField() {
			return false
		}
		return slices.Contains([]string{"impersonation", "Impersonating", "IsImpersonation"}, v.Name()) ||
			(v.Name() == "Act" && strings.HasSuffix(v.Pkg().Path(), "/common/tokenclaims"))
	}
	return false
}

func funcKey(f *types.Func) string { return f.Origin().FullName() }

// methodShape is a method set as name -> signature text, comparable across type-check universes.
func methodShape(t types.Type) map[string]string {
	out := map[string]string{}
	set := types.NewMethodSet(t)
	for i := range set.Len() {
		f := set.At(i).Obj().(*types.Func)
		sig := f.Type().(*types.Signature)
		// Types only: a TypeString of the signature would include the parameter names.
		shape := []string{strconv.FormatBool(sig.Variadic())}
		for _, tuple := range []*types.Tuple{sig.Params(), sig.Results()} {
			for v := range tuple.Variables() {
				shape = append(shape, types.TypeString(v.Type(), nil))
			}
			shape = append(shape, "->")
		}
		out[f.Name()] = strings.Join(shape, " ")
	}
	return out
}

type impersonationScan struct {
	impersonationFacts
	// ifaces holds, per interface method named somewhere, the interface's method shape.
	ifaces map[string]map[string]string
	names  map[string]string
}

// scanFuncs returns the functions node names, following local variables to what was assigned
// to them (a handler or wrapper built a few lines above its registration).
func (s *impersonationScan) scanFuncs(info *types.Info, node ast.Node, locals map[types.Object][]ast.Expr, seen map[types.Object]bool) []string {
	var out []string
	ast.Inspect(node, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		switch o := info.Uses[id].(type) {
		case *types.Func:
			key := funcKey(o)
			out = append(out, key)
			if recv := o.Type().(*types.Signature).Recv(); recv != nil && types.IsInterface(recv.Type()) {
				s.ifaces[key], s.names[key] = methodShape(recv.Type()), o.Name()
			}
		case *types.Var:
			if exprs, local := locals[o]; local && !seen[o] {
				seen[o] = true
				for _, e := range exprs {
					out = append(out, s.scanFuncs(info, e, locals, seen)...)
				}
			}
		}
		return true
	})
	return out
}

func localAssignments(info *types.Info, body ast.Node) map[types.Object][]ast.Expr {
	out := map[types.Object][]ast.Expr{}
	add := func(lhs []ast.Expr, rhs []ast.Expr) {
		for i, l := range lhs {
			id, ok := l.(*ast.Ident)
			if !ok || len(rhs) == 0 {
				continue
			}
			o := info.Defs[id]
			if o == nil {
				o = info.Uses[id]
			}
			if o != nil {
				out[o] = append(out[o], rhs[min(i, len(rhs)-1)])
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			add(st.Lhs, st.Rhs)
		case *ast.ValueSpec:
			lhs := make([]ast.Expr, len(st.Names))
			for i, id := range st.Names {
				lhs[i] = id
			}
			add(lhs, st.Values)
		}
		return true
	})
	return out
}

// registeredRoute answers the "METHOD /api/v1/..." constant a call registers, if it is one.
func registeredRoute(info *types.Info, call *ast.CallExpr) (string, bool) {
	if len(call.Args) < 2 {
		return "", false
	}
	tv, ok := info.Types[call.Args[0]]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	s := constant.StringVal(tv.Value)
	method, path, ok := strings.Cut(s, " ")
	return s, ok && method == strings.ToUpper(method) && strings.HasPrefix(path, "/api/v1/")
}

func (s *impersonationScan) scanDecl(p *packages.Package, fd *ast.FuncDecl) {
	fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok || fd.Body == nil {
		return
	}
	key, locals := funcKey(fn), localAssignments(p.TypesInfo, fd.Body)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if pattern, ok := registeredRoute(p.TypesInfo, x); ok {
				for _, arg := range x.Args[1:] {
					s.routes[pattern] = append(s.routes[pattern], s.scanFuncs(p.TypesInfo, arg, locals, map[types.Object]bool{})...)
				}
			}
		case *ast.ReturnStmt:
			ast.Inspect(x, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && isRefusalSentinel(p.TypesInfo.Uses[id]) {
					s.refuses[key] = true
				}
				return true
			})
		case *ast.Ident:
			if isImpersonationFact(p.TypesInfo.Uses[x]) && !middlewarePackage(p.PkgPath) {
				s.reads[key] = true
			}
		}
		return true
	})
	if !middlewarePackage(p.PkgPath) {
		s.refs[key] = append(s.refs[key], s.scanFuncs(p.TypesInfo, fd.Body, nil, nil)...)
	}
}

func scanImpersonation(pkgs []*packages.Package) impersonationFacts {
	s := &impersonationScan{
		impersonationFacts: impersonationFacts{refs: map[string][]string{}, refuses: map[string]bool{}, reads: map[string]bool{}, routes: map[string][]string{}},
		ifaces:             map[string]map[string]string{},
		names:              map[string]string{},
	}
	methods := map[*types.TypeName]map[string]string{}
	keys := map[*types.TypeName]map[string]string{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					s.scanDecl(p, fd)
				}
			}
		}
		for _, name := range p.Types.Scope().Names() {
			tn, ok := p.Types.Scope().Lookup(name).(*types.TypeName)
			if !ok || types.IsInterface(tn.Type()) {
				continue
			}
			ptr := types.NewPointer(tn.Type())
			methods[tn], keys[tn] = methodShape(ptr), map[string]string{}
			set := types.NewMethodSet(ptr)
			for i := range set.Len() {
				f := set.At(i).Obj().(*types.Func)
				keys[tn][f.Name()] = funcKey(f)
			}
		}
	}
	// An interface call may run any repo type that has the whole method set.
	for call, want := range s.ifaces {
		for tn, have := range methods {
			satisfies := true
			for name, sig := range want {
				satisfies = satisfies && have[name] == sig
			}
			if satisfies {
				s.refs[call] = append(s.refs[call], keys[tn][s.names[call]])
			}
		}
	}
	for key := range s.refuses {
		delete(s.reads, key)
	}
	return s.impersonationFacts
}

// refusalsFrom answers the functions on a path from roots that return a refusal.
func (f impersonationFacts) refusalsFrom(roots []string) []string {
	var out []string
	seen := map[string]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if seen[key] {
			continue
		}
		seen[key] = true
		if f.refuses[key] {
			out = append(out, key)
		}
		queue = append(queue, f.refs[key]...)
	}
	return out
}

// TestArch_ImpersonationRefusalsAreOnTheRoutePolicy: a route behind which a command or a
// domain rule refuses an impersonation session is refused by authn.ImpersonationRefused (and
// so published as x-impersonation-refused), or is pinned as refusing only some requests; and a
// function that treats such a session differently without an impersonation error is decided.
// A refusal no route reaches fails too: it is dead, or the trace lost it (a rule called only
// through a function value is not followed).
//
// Scope: production — every function and /api/v1 registration under internal/ and cmd/.
func TestArch_ImpersonationRefusalsAreOnTheRoutePolicy(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ImpersonationRefusalsAreOnTheRoutePolicy", func(t *testing.T, root, ext string) []finding {
		facts := scanImpersonation(typedPackages(t, root, ext, nil))
		repo := ext == ".go"
		var out []finding
		reached, readers, traced := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for pattern, roots := range facts.routes {
			by := facts.refusalsFrom(roots)
			for _, fn := range by {
				traced[fn] = true
			}
			if len(by) == 0 || authn.ImpersonationRefused(pattern) {
				continue
			}
			reached[pattern] = true
			if impersonationRefusedInSomeCases[pattern] == "" {
				out = append(out, finding{key: pattern, msg: by[0] + " refuses an impersonation session; refuse the route (authn.impersonationRefusedRoutes) or pin it in impersonationRefusedInSomeCases"})
			}
		}
		for fn := range facts.reads {
			readers[fn] = true
			if impersonationReadsThatDoNotAnswer[fn] == "" {
				out = append(out, finding{key: fn, msg: "reads the impersonation fact without an impersonation error: decide it in impersonationReadsThatDoNotAnswer"})
			}
		}
		if repo {
			for fn := range facts.refuses {
				if !traced[fn] {
					out = append(out, finding{key: fn, msg: "returns an impersonation refusal but no route is traced to it: delete it, or teach the gate the call"})
				}
			}
			// A route the scan does not see cannot be checked.
			for _, reg := range apiRoutes(t) {
				if _, ok := facts.routes[reg.Pattern]; !ok {
					out = append(out, finding{key: reg.Pattern, msg: "registered, but its handler is not visible to this gate: register it with a constant pattern"})
				}
			}
			requireEntriesExamined(t, "impersonationRefusedInSomeCases", slices.Collect(maps.Keys(impersonationRefusedInSomeCases)), reached)
			requireEntriesExamined(t, "impersonationReadsThatDoNotAnswer", slices.Collect(maps.Keys(impersonationReadsThatDoNotAnswer)), readers)
		}
		return out
	})
}
