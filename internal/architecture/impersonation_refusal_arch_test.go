// impersonation_refusal_arch_test.go — the route policy says everywhere an impersonation
// session is refused, commands and domain rules included.
package architecture_test

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/leadkart/leadkart-go/internal/common/authn"
)

// pinnedRefusals is a route left off the policy and exactly the refusals behind it: refusing
// function -> how many times it refuses. A new or moved one fails.
type pinnedRefusals struct {
	why      string
	refusers map[string]int
}

// impersonationRefusedInSomeCases are the routes that reach a rule refusing an impersonation
// session for SOME requests only, so the route stays open and unflagged.
var impersonationRefusedInSomeCases = map[string]pinnedRefusals{
	"GET /api/v1/email-change-requests":             {why: "lists the requests; the rule only drops the ones the caller could decide", refusers: map[string]int{"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayManageCredentialsIn": 1}},
	"GET /api/v1/email-change-requests/{requestId}": {why: "shows one; the rule only decides whether a company approver sees it", refusers: map[string]int{"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayManageCredentialsIn": 1}},
	"GET /api/v1/home/summary":                      {why: "the rules only say which queue widgets are filled", refusers: map[string]int{"(*github.com/leadkart/leadkart-go/internal/orders/domain/approval.Request).MayDecide": 1, "(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayManageCredentialsIn": 1}},
	"GET /api/v1/orders/approvals":                  {why: "lists; the rule only says which rows the caller may decide", refusers: map[string]int{"(*github.com/leadkart/leadkart-go/internal/orders/domain/approval.Request).MayDecide": 1}},
	"GET /api/v1/orders/approvals/{approvalId}":     {why: "shows one; the rule only says whether the caller may decide it", refusers: map[string]int{"(*github.com/leadkart/leadkart-go/internal/orders/domain/approval.Request).MayDecide": 1}},
	"GET /api/v1/permission-requests":               {why: "lists; the rule only drops the ones the caller could decide", refusers: map[string]int{"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayDecide": 1}},
	"GET /api/v1/permission-requests/{requestId}":   {why: "shows one; the rule only says what the caller may do with it", refusers: map[string]int{"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayDecide": 1}},
}

// impersonationPolicy is the middleware that applies the route policy: its refusal is the
// policy itself, so no route is traced to it. Function -> how many times it refuses.
var impersonationPolicy = map[string]int{
	"github.com/leadkart/leadkart-go/internal/common/authn.RequireFreshStamp": 1,
}

// impersonationRefusersAsValues are the places that pass on a function reaching a refusal
// instead of calling it: "<function> uses <function>".
var impersonationRefusersAsValues = map[string]string{
	"(github.com/leadkart/leadkart-go/internal/home/app/query.ApprovalQueueHandler).Handle uses (github.com/leadkart/leadkart-go/internal/home/app/query.callerQueue).addOrders":       "run by the loop that lists it",
	"(github.com/leadkart/leadkart-go/internal/home/app/query.ApprovalQueueHandler).Handle uses (github.com/leadkart/leadkart-go/internal/home/app/query.callerQueue).addEmailChanges": "run by the loop that lists it",
	"github.com/leadkart/leadkart-go/internal/host.NewServer uses github.com/leadkart/leadkart-go/internal/host.homeCallerAuthority":                                                   "answers two bools: it cannot refuse",
}

// pinnedReads is a function that reads the impersonation fact: how many times it reads it,
// and what for. A new read in it fails, so a second refusal under another code does too.
type pinnedReads struct {
	n   int
	why string
}

// impersonationReads: each function refuses with impersonationrefusal.Err, narrows what the
// session sees or does, or carries the fact on. A new reader is decided here: a refusal of a
// whole route belongs in authn.impersonationRefusedRoutes as well.
var impersonationReads = map[string]pinnedReads{
	"(*github.com/leadkart/leadkart-go/internal/common/tokenclaims.Claims).IsImpersonation":                    {1, "the accessor"},
	"(github.com/leadkart/leadkart-go/internal/common/authn.ActorFacts).EffectiveRank":                         {1, "the rank an impersonation session ranks as"},
	"github.com/leadkart/leadkart-go/internal/common/authn.ActorMembershipID":                                  {1, "attributes the act to no member"},
	"github.com/leadkart/leadkart-go/internal/common/authn.FactsFrom":                                          {3, "carries the fact into the actor facts"},
	"github.com/leadkart/leadkart-go/internal/common/authn.IdempotencyCallerKeyer":                             {2, "keys replays by the session"},
	"github.com/leadkart/leadkart-go/internal/common/authn.IsPlatformOperator":                                 {1, "a session is not a platform operator"},
	"github.com/leadkart/leadkart-go/internal/common/authn.RequireAuth":                                        {5, "puts the actor claim on the context"},
	"github.com/leadkart/leadkart-go/internal/common/authn.RequireFreshStamp":                                  {2, "the route policy, and the suspended-company gate on writes"},
	"github.com/leadkart/leadkart-go/internal/common/authn.callerFreshness":                                    {3, "checks the session is still alive"},
	"github.com/leadkart/leadkart-go/internal/common/authn.endDeadSession":                                     {3, "ends a dead session"},
	"github.com/leadkart/leadkart-go/internal/common/authn.operatorPerson":                                     {3, "names the operator"},
	"github.com/leadkart/leadkart-go/internal/common/authn.tenantPlaneMayHold":                                 {2, "widens: the session holds the company's permissions"},
	"github.com/leadkart/leadkart-go/internal/common/authn.verifiedRefusal":                                    {5, "records the operator on a refused write"},
	"(*github.com/leadkart/leadkart-go/internal/identity/app/jwt.Issuer).Issue":                                {1, "writes the actor claim"},
	"(*github.com/leadkart/leadkart-go/internal/identity/app/jwt.Issuer).Verify":                               {4, "reads the actor claim back"},
	"github.com/leadkart/leadkart-go/internal/identity/app/query.AuthorityFrom":                                {2, "carries the fact into the actor"},
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority.NewActor":                              {4, "refuses an impersonation actor claiming platform authority, not a request"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).IsImpersonation":               {1, "the accessor"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).ActsAsMemberOf":                {1, "attributes the act to the operator instead of a member"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).NeedsFreshFacts":               {1, "the session has no membership to re-read"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).DecidesWholeTenant":            {1, "narrows the approver queue"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayDecideAny":                  {1, "says whether approval queues are shown"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayDecideEmailChangesAsStaff":  {1, "the platform queue, whose routes are all refused"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayManageRolesIn":              {1, "widens: the session manages the impersonated company's roles"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayConferManaged":              {1, "refuses the platform's managed role names only, a value in an otherwise open request"},
	"github.com/leadkart/leadkart-go/internal/identity/ports.handleGetCapabilities":                            {2, "describes the session"},
	"github.com/leadkart/leadkart-go/internal/identity/ports.signedInSession":                                  {1, "the signed-in MFA routes, all refused"},
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.handleCreateGSTRate":                       {2, "records the operator"},
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.handlePatchGSTRate":                        {2, "records the operator"},
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.handlePatchSettings":                       {2, "records the operator"},
	"github.com/leadkart/leadkart-go/internal/companysettings/ports.scheduleActor":                             {2, "records the operator"},
	"github.com/leadkart/leadkart-go/internal/home/ports.callerOf":                                             {2, "carries the fact into the query"},
	"github.com/leadkart/leadkart-go/internal/home/ports.handleSummary":                                        {1, "no stored layout for the session"},
	"(github.com/leadkart/leadkart-go/internal/home/app/query.Caller).DecidesOrders":                           {1, "an empty order queue"},
	"github.com/leadkart/leadkart-go/internal/host/bridges.approvalCaller":                                     {2, "carries the fact into the orders caller"},
	"github.com/leadkart/leadkart-go/internal/orders/ports.CallerOf":                                           {2, "carries the fact into the orders caller"},
	"github.com/leadkart/leadkart-go/internal/orders/ports.handleReverseCreditNote":                            {2, "widens: an operator SuperAdmin keeps the authority its session acts with"},
	"github.com/leadkart/leadkart-go/internal/orders/ports.setTargetsCommand":                                  {2, "records the operator"},
	"(github.com/leadkart/leadkart-go/internal/orders/domain/approval.DecisionFacts).Decider":                  {2, "carries the fact into the decision, which refuses"},
	"(github.com/leadkart/leadkart-go/internal/orders/domain/approval.DecisionFacts).DecideBox":                {1, "an empty decide box"},
	"(*github.com/leadkart/leadkart-go/internal/orders/domain/approval.Request).MayDecide":                     {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/app/command.ApprovePermissionRequestHandler).Handle":   {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/app/command.CreateEmailChangeRequestHandler).Handle":   {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/app/command.DenyPermissionRequestHandler).Handle":      {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/app/command.RequestPermissionElevationHandler).Handle": {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayManageCredentialsAsStaff":   {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayManageCredentialsIn":        {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).MayReturnMembersIn":            {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/identity/domain/authority.Actor).mayDecide":                     {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/orders/app/command.PostWriteOffHandler).Handle":                 {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/orders/app/command.RequestDiscountApprovalHandler).Handle":      {1, "the guard of its refusal"},
	"(github.com/leadkart/leadkart-go/internal/orders/app/command.ReverseWriteOffHandler).Handle":              {1, "the guard of its refusal"},
	"github.com/leadkart/leadkart-go/internal/identity/ports.handleSwitchCompany":                              {1, "the guard of its refusal"},
}

// impersonationFacts is what the gate learns from the typed packages.
type impersonationFacts struct {
	// refs maps a function to the functions its body names (calls and method values alike).
	refs map[string][]string
	// refuses counts, per function, the uses of impersonationrefusal.Err (errors.Is aside)
	// and of httpanswer.WriteImpersonationRefused (where it does not answer that error).
	refuses map[string]int
	// reads counts, per function, the reads of the impersonation fact.
	reads map[string]int
	// routes maps a registered /api/v1 pattern to the functions its registration names.
	routes map[string][]string
	// passed are the "<function> uses <function>" values that reach a refusal.
	passed []string
	// forbidden are the other ways to express the refusal, keyed by the declaration.
	forbidden map[string]string
}

const impersonationCode = "impersonation_not_allowed"

func isRefusalSentinel(o types.Object) bool {
	v, ok := o.(*types.Var)
	return ok && v.Pkg() != nil && v.Name() == "Err" && v.Parent() == v.Pkg().Scope() &&
		strings.HasSuffix(v.Pkg().Path(), "/common/impersonationrefusal")
}

func isRefusalWriter(o types.Object) bool {
	f, ok := o.(*types.Func)
	return ok && f.Name() == "WriteImpersonationRefused" && strings.HasSuffix(f.Pkg().Path(), "/common/httpanswer")
}

// refusalMappings finds, under root, the sentinel uses that only test an error (the second
// argument of errors.Is) and the blocks that run only for that error.
func refusalMappings(info *types.Info, root ast.Node) (tests map[*ast.Ident]bool, answers []ast.Node) {
	tests = map[*ast.Ident]bool{}
	isTest := func(e ast.Expr) bool {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return false
		}
		if f, ok := typeutil.Callee(info, call).(*types.Func); !ok || f.FullName() != "errors.Is" {
			return false
		}
		sel, ok := call.Args[1].(*ast.SelectorExpr)
		if !ok || !isRefusalSentinel(info.Uses[sel.Sel]) {
			return false
		}
		tests[sel.Sel] = true
		return true
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			isTest(x)
		case *ast.IfStmt:
			if isTest(x.Cond) {
				answers = append(answers, x.Body)
			}
		case *ast.CaseClause:
			if len(x.List) == 1 && isTest(x.List[0]) {
				for _, st := range x.Body {
					answers = append(answers, st)
				}
			}
		}
		return true
	})
	return tests, answers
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

// signatureShape is the types of a signature, comparable across type-check universes.
func signatureShape(sig *types.Signature) string {
	// Types only: a TypeString of the signature would include the parameter names.
	shape := []string{strconv.FormatBool(sig.Variadic())}
	for _, tuple := range []*types.Tuple{sig.Params(), sig.Results()} {
		for v := range tuple.Variables() {
			shape = append(shape, types.TypeString(v.Type(), nil))
		}
		shape = append(shape, "->")
	}
	return strings.Join(shape, " ")
}

// methodShape is a method set as name -> signature shape.
func methodShape(t types.Type) map[string]string {
	out := map[string]string{}
	set := types.NewMethodSet(t)
	for i := range set.Len() {
		f := set.At(i).Obj().(*types.Func)
		out[f.Name()] = signatureShape(f.Type().(*types.Signature))
	}
	return out
}

type impersonationScan struct {
	impersonationFacts
	// ifaces holds, per interface method named somewhere, the interface's method shape.
	ifaces map[string]map[string]string
	names  map[string]string
	// values holds the {function, function it uses as a value rather than calls} pairs,
	// route registrations aside: where such a value is run cannot be followed.
	values map[[2]string]bool
}

// takeValues records the functions under body that are used as values. skip holds the
// arguments of route registrations, which are followed.
func (s *impersonationScan) takeValues(info *types.Info, user string, body ast.Node, skip []ast.Expr) {
	called := map[*ast.Ident]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if x, ok := n.(ast.Expr); ok && slices.Contains(skip, x) {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			fun := ast.Unparen(x.Fun)
			switch g := fun.(type) {
			case *ast.IndexExpr:
				fun = g.X
			case *ast.IndexListExpr:
				fun = g.X
			}
			switch g := fun.(type) {
			case *ast.Ident:
				called[g] = true
			case *ast.SelectorExpr:
				called[g.Sel] = true
			}
		case *ast.Ident:
			if f, ok := info.Uses[x].(*types.Func); ok && !called[x] {
				s.values[[2]string{user, funcKey(f)}] = true
				if recv := f.Type().(*types.Signature).Recv(); recv != nil && types.IsInterface(recv.Type()) {
					s.ifaces[funcKey(f)], s.names[funcKey(f)] = methodShape(recv.Type()), f.Name()
				}
			}
		}
		return true
	})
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
	tests, answers := refusalMappings(p.TypesInfo, fd.Body)
	answering := func(at token.Pos) bool {
		return slices.ContainsFunc(answers, func(n ast.Node) bool { return n.Pos() <= at && at < n.End() })
	}
	// The arguments of the registrations, to the pattern each registers.
	registered := map[ast.Expr]string{}
	// refused counts a refusal against the function, or against the route whose registration
	// writes it out.
	refused := func(at token.Pos) {
		for arg, pattern := range registered {
			if arg.Pos() <= at && at < arg.End() {
				inline := "inline handler of " + pattern
				if s.refuses[inline]++; s.refuses[inline] == 1 {
					s.routes[pattern] = append(s.routes[pattern], inline)
				}
				return
			}
		}
		s.refuses[key]++
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if pattern, ok := registeredRoute(p.TypesInfo, x); ok {
				for _, arg := range x.Args[1:] {
					registered[arg] = pattern
					s.routes[pattern] = append(s.routes[pattern], s.scanFuncs(p.TypesInfo, arg, locals, map[types.Object]bool{})...)
				}
			}
		case *ast.Ident:
			o := p.TypesInfo.Uses[x]
			switch {
			case isRefusalSentinel(o):
				if !tests[x] {
					refused(x.Pos())
				}
			case isRefusalWriter(o):
				if !answering(x.Pos()) {
					refused(x.Pos())
				}
			case isImpersonationFact(o):
				s.reads[key]++
			}
		}
		return true
	})
	s.refs[key] = append(s.refs[key], s.scanFuncs(p.TypesInfo, fd.Body, nil, nil)...)
	s.takeValues(p.TypesInfo, key, fd.Body, slices.Collect(maps.Keys(registered)))
}

// scanPackageVars records what a package variable's value does: the functions it names, as no
// body is traced to it and where they run cannot be followed, and the reads of the
// impersonation fact, a func literal's included.
func (s *impersonationScan) scanPackageVars(p *packages.Package, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		v, ok := spec.(*ast.ValueSpec)
		if !ok || d.Tok != token.VAR {
			continue
		}
		for i, value := range v.Values {
			key := p.PkgPath + "." + v.Names[i].Name
			// Any number of variables are called _: each takes its own pin.
			if v.Names[i].Name == "_" {
				at := p.Fset.Position(v.Names[i].Pos())
				key += fmt.Sprintf(" at %s:%d:%d", filepath.Base(at.Filename), at.Line, at.Column)
			}
			ast.Inspect(value, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && isImpersonationFact(p.TypesInfo.Uses[id]) {
					s.reads[key]++
				}
				return true
			})
			for _, fn := range s.scanFuncs(p.TypesInfo, value, nil, nil) {
				s.values[[2]string{key, fn}] = true
			}
		}
	}
}

// scanForbidden records the refusals written outside the one way: the problem code spelled
// anywhere but its writer, and the sentinel or writer held by a package variable.
func (s *impersonationScan) scanForbidden(p *packages.Package, d ast.Decl) {
	name := p.PkgPath
	switch x := d.(type) {
	case *ast.FuncDecl:
		if fn, ok := p.TypesInfo.Defs[x.Name].(*types.Func); ok {
			name = funcKey(fn)
		}
	case *ast.GenDecl:
		if len(x.Specs) > 0 {
			if v, ok := x.Specs[0].(*ast.ValueSpec); ok {
				name += "." + v.Names[0].Name
			}
		}
	}
	// The writer itself, and the host tests' helper that expects its answer.
	mayName := strings.HasSuffix(p.PkgPath, "/common/httpanswer") || strings.HasSuffix(p.PkgPath, "/host/hosttest")
	_, packageLevel := d.(*ast.GenDecl)
	ast.Inspect(d, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && packageLevel {
			if o := p.TypesInfo.Uses[id]; isRefusalSentinel(o) || isRefusalWriter(o) {
				s.forbidden[name] = "holds the impersonation refusal in a package variable, where its use cannot be traced: name it where it refuses"
			}
		}
		e, ok := n.(ast.Expr)
		if !ok || mayName {
			return true
		}
		if v := p.TypesInfo.Types[e].Value; v != nil && v.Kind() == constant.String && constant.StringVal(v) == impersonationCode {
			s.forbidden[name] = "spells " + impersonationCode + ": refuse with impersonationrefusal.Err or httpanswer.WriteImpersonationRefused"
			return false
		}
		return true
	})
}

func scanImpersonation(pkgs []*packages.Package) impersonationFacts {
	s := &impersonationScan{
		impersonationFacts: impersonationFacts{
			refs: map[string][]string{}, refuses: map[string]int{}, reads: map[string]int{},
			routes: map[string][]string{}, forbidden: map[string]string{},
		},
		ifaces: map[string]map[string]string{},
		names:  map[string]string{},
		values: map[[2]string]bool{},
	}
	methods := map[*types.TypeName]map[string]string{}
	keys := map[*types.TypeName]map[string]string{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				s.scanForbidden(p, d)
				switch x := d.(type) {
				case *ast.FuncDecl:
					s.scanDecl(p, x)
				case *ast.GenDecl:
					s.scanPackageVars(p, x)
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
	for use := range s.values {
		if len(s.refusalsFrom([]string{use[1]})) > 0 {
			s.passed = append(s.passed, use[0]+" uses "+use[1])
		}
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
		if _, policy := impersonationPolicy[key]; f.refuses[key] > 0 && !policy {
			out = append(out, key)
		}
		queue = append(queue, f.refs[key]...)
	}
	return out
}

// TestArch_ImpersonationRefusalsAreOnTheRoutePolicy: a route behind which a command or a
// domain rule refuses an impersonation session is refused by authn.ImpersonationRefused (and
// so published as x-impersonation-refused), or is pinned with exactly those refusals.
//
// There is one way to refuse: impersonationrefusal.Err, answered by
// httpanswer.WriteImpersonationRefused. Spelling the problem code elsewhere, or holding
// either in a package variable, fails. Every function that reads the impersonation fact is
// pinned with its number of reads. A refusal no route reaches fails: it is dead,
// or the trace lost it. So does passing a function that reaches a refusal as a value
// outside a registration, unless that use is pinned.
//
// What this cannot prove:
//   - that a pinned read does not turn into a refusal under another error or code (the
//     number of reads is the same);
//   - that a caller of a refusing rule passes the refusal on rather than dropping it, so a
//     pinned route's "some requests only" is a reviewer's claim;
//   - a code assembled at run time, or a fact copied into another field or variable and read
//     there;
//   - where a func literal is run when it is stored or passed on rather than called by the
//     function that writes it (its refusal counts for that function), or a handler that
//     reaches its registration only through a struct field or a parameter.
//
// Scope: production — every declaration and /api/v1 registration under internal/ and cmd/.
func TestArch_ImpersonationRefusalsAreOnTheRoutePolicy(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ImpersonationRefusalsAreOnTheRoutePolicy", func(t *testing.T, root, ext string) []finding {
		facts := scanImpersonation(typedPackages(t, root, ext, nil))
		repo := ext == ".go"
		var out []finding
		for key, msg := range facts.forbidden {
			out = append(out, finding{key: key, msg: msg})
		}
		passers := map[string]bool{}
		for _, use := range facts.passed {
			passers[use] = true
			if impersonationRefusersAsValues[use] == "" {
				out = append(out, finding{key: use, msg: "reaches an impersonation refusal and is passed as a value, so the routes that run it cannot be traced: call it, or pin it in impersonationRefusersAsValues"})
			}
		}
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
			got := map[string]int{}
			for _, fn := range by {
				got[fn] = facts.refuses[fn]
			}
			if pin := impersonationRefusedInSomeCases[pattern]; !maps.Equal(got, pin.refusers) {
				out = append(out, finding{key: pattern, msg: fmt.Sprintf("refuses an impersonation session behind it (%v, pinned %v): refuse the route (authn.impersonationRefusedRoutes) or pin exactly these in impersonationRefusedInSomeCases", got, pin.refusers)})
			}
		}
		for fn, n := range facts.reads {
			readers[fn] = true
			if pin := impersonationReads[fn]; pin.n != n {
				out = append(out, finding{key: fn, msg: fmt.Sprintf("reads the impersonation fact %d times, pinned %d: decide it in impersonationReads", n, pin.n)})
			}
		}
		if repo {
			for fn := range facts.refuses {
				if _, policy := impersonationPolicy[fn]; !traced[fn] && !policy {
					out = append(out, finding{key: fn, msg: "returns an impersonation refusal but no route is traced to it: delete it, or teach the gate the call"})
				}
			}
			for fn, n := range impersonationPolicy {
				if facts.refuses[fn] != n {
					out = append(out, finding{key: fn, msg: fmt.Sprintf("the route policy's middleware refuses %d times, pinned %d", facts.refuses[fn], n)})
				}
			}
			// A route the scan does not see cannot be checked.
			for _, reg := range apiRoutes(t) {
				if _, ok := facts.routes[reg.Pattern]; !ok {
					out = append(out, finding{key: reg.Pattern, msg: "registered, but its handler is not visible to this gate: register it with a constant pattern"})
				}
			}
			requireEntriesExamined(t, "impersonationRefusersAsValues", slices.Collect(maps.Keys(impersonationRefusersAsValues)), passers)
			requireEntriesExamined(t, "impersonationRefusedInSomeCases", slices.Collect(maps.Keys(impersonationRefusedInSomeCases)), reached)
			requireEntriesExamined(t, "impersonationReads", slices.Collect(maps.Keys(impersonationReads)), readers)
		}
		return out
	})
}
