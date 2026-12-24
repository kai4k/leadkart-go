// wire_identity.go — the composition root of the Identity module: its repositories, the Argon2 gate,
// the JWT issuer and the handlers built on them.

package host

import (
	crand "crypto/rand"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/listregistry"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

// IdentityWiring groups the Identity composition outputs that main()
// threads into the HTTP server (validator, app, issuer) AND the
// subscriber router (families repo + cache for invalidation hookup
// landing in the next commit).
//
// Returned from [buildIdentityApp] so test fixtures + production share
// the same construction path; tests substitute miniredis-backed
// HybridCache to exercise the full stack.
type IdentityWiring struct {
	App            app.Application
	Issuer         *jwt.Issuer
	StampCache     *adapters.SecurityStampCache
	StampValidator *adapters.SecurityStampValidator
	Families       *adapters.RefreshTokenFamilyRepository
	Persons        *adapters.PersonRepository
	// BulkImport is the per-company bulk import budget every bulk route spends at the port (one instance,
	// shared by every kind; newServer hands it to each module's AddBulkRoutes).
	BulkImport bulkimporthttp.Limiter
	// Janitor writes the impersonation ends the process notices itself (review AUD N2-4); main runs it
	// with the server.
	Janitor *ImpersonationJanitor
	// ArgonGate bounds concurrent Argon2id work for every command that hashes or
	// verifies a password (exposed so a wiring test can saturate it).
	ArgonGate *argon2.Gate
	// MfaFactors is the second-factor store (exposed so the http harness can seed a factor).
	MfaFactors *adapters.MfaRepositoryPG
	// MfaBox seals a seeded factor under the wiring's keyring (the http harness).
	MfaBox *adapters.MfaSecretBox
}

// ----- Identity wiring -------------------------------------------------------

// WireIdentity wires the Identity Application from a pgxpool +
// HybridCache + config + clock. Extracted from run() so tests construct
// an Application backed by a testcontainers pool + miniredis without
// going through the env-var config path.
//
// Returns an [identityWiring] carrying every output the composition
// root needs: Application (HTTP handler graph), Issuer (Verifier for
// the authn middleware), StampCache + StampValidator (route freshness
// gate + subscriber-side invalidation), Families (subscriber
// dependency).
func WireIdentity(deps Deps, cfg config.AppConfig) (IdentityWiring, error) {
	pool, tx, now, hybridCache := deps.Pool, deps.Tx, deps.Now, deps.Cache
	tenants := adapters.NewTenantRepository(pool, tx)
	licences := adapters.NewCompanyLicenceRepository(tx)
	persons := adapters.NewPersonRepository(pool, tx)
	logins := adapters.NewLoginRepository(pool, tx) // ADR 0079 amendment: a login is (company, email)
	memberships := adapters.NewMembershipRepository(pool, tx)
	reportingHistory := adapters.NewReportingHistoryPG(pool, tx)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	preferences := adapters.NewPreferenceRepository(pool, tx)
	roles := adapters.NewRoleRepository(pool, tx)
	roleHierarchyEdges := adapters.NewRoleHierarchyEdgeRepository(pool, tx)
	permissionRequests := adapters.NewPermissionRequestRepository(pool, tx)
	memberHandovers := adapters.NewMemberHandoverPG(pool, tx)
	authRouter := adapters.NewAuthRouterPG(pool, tx)
	authorityLock := adapters.NewAuthorityLockPG() // ADR 0069: per-tenant lock for every authority-changing command
	newStamp := func() person.SecurityStamp { return person.NewSecurityStamp(ids.NewV7()) }
	newTokenID := func() refreshtoken.TokenID { return refreshtoken.TokenID(ids.NewV7().String()) }
	newSessionID := func() string { return ids.NewV7().String() }
	personChangeGuard := command.NewPersonChangeGuard(tx, authorityLock, memberships, roles, persons, logins, newStamp, now) // last-owner guard for person-level changes
	permResolver := permissions.NewResolver(memberships, roles, time.Now)
	// Admin-managed sign-in (ADR 0078): the email-change request workflow; a leaver's pending
	// request is cancelled in the deactivation's transaction.
	emailChangeRequests := adapters.NewEmailChangeRequestRepository(pool, tx)
	authorityReads := command.NewAuthorityReads(memberships, roles, persons)
	reportingTree := adapters.NewReportingTreePG(tx, slog.Default(), otel.Meter(adapters.ReportingTreeMeterName))
	savedViews := adapters.NewSavedViewRepository(tx)
	permissionHolders := adapters.NewPermissionHolderReader(pool, tx)
	emailChanges := command.NewEmailChangeRequestHandlers(personChangeGuard, tx, authorityLock, memberships, roles, persons, logins, newStamp, families, emailChangeRequests, now,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, func() person.ID { return person.ID(ids.NewV7().String()) })
	// One mark-as-left handler decides a hand-over and answers its preview, by the same rules (ADR 0077).
	markMemberLeft := command.NewMarkMemberLeftHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, emailChanges.Leavers, now).WithHandover(command.HandoverDeps{
		Requests: permissionRequests, Store: memberHandovers, NewID: func() string { return ids.NewV7().String() },
		Transfer: command.NewTransferReportsHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now, func() string { return ids.NewV7().String() }),
		Team:     NewProductionHierarchyReader(tx),
	})
	retryHandover := command.NewRetryHandoverHandler(tx, authorityLock, memberships, roles, persons, memberHandovers, memberHandovers,
		adapters.NewOutboxEnqueuer(), now, func() string { return ids.NewV7().String() })

	// Read-side adapters per ADR 00xx boundary discipline (app/query/
	// depends on the interface; concrete sqlc-aware impl lives in
	// adapters/). [audit.Reader] is declared in internal/common/audit/
	// next to its writer counterpart.
	var auditReader audit.Reader = adapters.NewAuditReaderPG(pool, tx)
	actorDirectory := adapters.NewActorDirectoryPG(pool, tx) // names the people behind audit rows (C4-2)
	companyDirectory := adapters.NewCompanyDirectoryPG(pool) // names the companies platform rows point at (RW3-1)
	var searchIndex query.SearchIndex = adapters.NewSearchIndexPG(pool, tx)
	var statsReader query.PlatformStatsReader = adapters.NewPlatformStatsReaderPG(pool, tx)

	stampCache := adapters.NewSecurityStampCache(hybridCache, logins)
	// A committed write that rotates a stamp evicts the cached one right after the
	// commit, in this process: the old access token stops working at once instead
	// of up to the 30 s TTL (the cache is the shared L2, so every instance sees it).
	persons.WithStampEvictor(stampCache)
	logins.WithStampEvictor(stampCache)
	// A stamp eviction that fails after the commit is counted and logged (rate-limited),
	// not swallowed: until the cache expires the old access token still works.
	persons.WithEvictionTelemetry(slog.Default(), otel.Meter("leadkart/identity"))
	// One impersonation session store serves the session commands AND the request
	// gate (ADR 0069 D2): an impersonation token is live only while its session is.
	// It lives in Postgres (identity.impersonation_sessions): a session survives a
	// deploy and is the same on every replica.
	impersonationStore := adapters.NewImpersonationStorePG(pool, tx, now)
	// A session the process ends itself (it expired; the operator's stamp rotated; the operator signed
	// in elsewhere) is taken out and leaves identity.impersonation_ended.v1 with that reason in one
	// transaction (review AUD N-2, sec1 I3): the gate ends a dead operator's session at once, the janitor
	// the expired ones every interval; main runs the janitor with the server.
	impersonationEnder := command.NewImpersonationEnder(tx, impersonationStore, adapters.NewOutboxEnqueuer(), now)
	janitor := NewImpersonationJanitor(impersonationStore, impersonationEnder, slog.Default())
	stampValidator := adapters.NewSecurityStampValidator(stampCache).WithImpersonationSessions(impersonationStore).WithSessionEnder(impersonationEnder.End)

	previous := make([]jwt.SigningKey, len(cfg.JWT.PreviousKeys))
	for i, p := range cfg.JWT.PreviousKeys {
		previous[i] = jwt.SigningKey{KeyID: p.KeyID, Secret: []byte(p.SigningKey)}
	}
	issuer, err := jwt.NewIssuer(jwt.SigningKey{
		KeyID:  cfg.JWT.KeyID,
		Secret: []byte(cfg.JWT.SigningKey),
	}, previous, now)
	if err != nil {
		return IdentityWiring{}, fmt.Errorf("jwt issuer: %w", err)
	}

	// The refresh successor is derived, not stored: HMAC under a key derived from
	// the JWT signing secret (ADR 0068 D10). Nothing new to provision.
	successorKey, err := refreshmint.DeriveSuccessorKey([]byte(cfg.JWT.SigningKey))
	if err != nil {
		return IdentityWiring{}, fmt.Errorf("derive refresh successor key: %w", err)
	}

	dummyHash, err := argon2.Hash("dummy-for-timing-flatten")
	if err != nil {
		return IdentityWiring{}, fmt.Errorf("dummy hash: %w", err)
	}

	// Breach checker: offline list seeded with HIBP top-N weakest
	// passwords. Production swap to k-anonymity API per
	// `security.md` "Password breach check" is a one-line
	// constructor change — all consumers depend on the
	// [passwordpolicy.Checker] interface, not the concrete impl.
	breachChecker := adapters.NewOfflinePasswordList()

	// LeadKart sends no email (ADR 0078, superseding the email flows of ADR 0057): an
	// admin resets a forgotten password and changes a sign-in email, and the member
	// learns of it in their inbox (the notifications worker). No email.Gateway is wired.

	// Aggregate-ID factories per the Pure Domain refactor (ADR 0047 +
	// Khorikov §8). Handlers depend on `func() <T>.ID` injected at
	// composition; production wires UUIDv7 via the `ids` package, tests
	// pin deterministic counters. Function-type (not interface) per the
	// Go stdlib pattern (http.HandlerFunc, sort.Slice less-func) and
	// mirrors our `now func() time.Time` injection.
	newTenantID := func() tenancy.ID { return tenancy.ID(ids.NewV7().String()) }
	newPersonID := func() person.ID { return person.ID(ids.NewV7().String()) }
	newMembershipID := func() memberid.ID { return memberid.ID(ids.NewV7().String()) }
	newFamilyID := func() refreshtoken.FamilyID { return refreshtoken.FamilyID(ids.NewV7().String()) }
	newPermissionRequestID := func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) }
	newOverrideID := ids.NewV7
	newRoleID := func() role.ID { return role.ID(ids.NewV7().String()) }
	newRoleHierarchyEdgeID := func() rolehierarchy.ID { return rolehierarchy.ID(ids.NewV7().String()) }

	// Every command that hashes or verifies a password runs under ONE gate: the
	// process-wide bound on concurrent Argon2id work (ADR 0068 D12).
	argonCfg := cfg.Argon2
	if argonCfg.MaxConcurrent == 0 {
		argonCfg = config.Defaults().Argon2 // partial test configs; Validate guarantees it in production
	}
	argonGate := argon2.NewGate(argonCfg.MaxConcurrent, argonCfg.QueueTimeout,
		argon2.WithPerPerson(argonCfg.MaxPerPerson), argon2.WithReserved(argonCfg.ReservedAuthenticated),
		argon2.WithMeter(otel.Meter("leadkart/identity")))
	changePasswordLimit := cfg.RateLimit.ChangePassword
	if changePasswordLimit.Burst == 0 {
		changePasswordLimit = config.Defaults().RateLimit.ChangePassword
	}
	changePasswordAttempts := httpmw.NewKeyedLimiter(httpmw.LimiterConfig{
		RatePerSecond: changePasswordLimit.PerMinute / 60,
		Burst:         changePasswordLimit.Burst,
	})
	// The phantom counter's key derives from the server secret (the JWT signing
	// key), so no plain or unsalted-hashed address of a non-user is ever stored.
	// A dedicated key (LEADKART_IDENTITY__LOCKOUT_KEY) so that rotating the JWT signing
	// key does not reset the phantom counters while real accounts stay locked. Outside
	// production an unset key falls back to the signing key, with a WARN.
	lockoutKey, fromSigningKey, err := pseudonymSecret(cfg)
	if err != nil {
		return IdentityWiring{}, err
	}
	if fromSigningKey {
		slog.Warn("LEADKART_IDENTITY__LOCKOUT_KEY is not set: the phantom lockout key is derived from the JWT signing key, so a signing-key rotation resets the phantom counters while real accounts stay locked (a short 423-vs-401 oracle). Required in production.")
	}
	// The known browsers' digest is keyed by the same secret, so a rotation of the JWT signing key resets
	// no browser's count (review M2).
	issuer.UseDeviceDigestKey(lockoutKey)
	phantomLockout := adapters.NewPhantomLockoutRepository(pool, tx, lockoutKey)
	tokenAttempts := newTokenAttemptLimiters(cfg.RateLimit)
	login := command.NewLoginHandler(authRouter, logins, families, tenants, persons, permResolver, issuer, now, cfg.Refresh.AbsoluteTTL, cfg.Refresh.SlidingTTL, dummyHash, newFamilyID, newTokenID, phantomLockout, tx).WithArgonGate(argonGate).
		WithDeviceCounts(adapters.NewDeviceCountRepository(pool, tx))
	mfaBox, err := MfaSecretBox(cfg)
	if err != nil {
		return IdentityWiring{}, err
	}
	// every writer of the second factor goes through the repository wrapped with the guard eviction (round 3, M-F)
	mfaStore := adapters.NewMfaRepositoryPG(pool, tx)
	mfaFactors := mfa.WithLivenessHook(mfaStore, adapters.GuardEvictionHook(stampCache))
	mfaRequired := StaffMfaRequired(cfg)
	mfaCodes := adapters.NewMfaCodeCountsPG(pool, tx)
	login = login.WithMfa(command.MfaSettings{
		Factors: mfaFactors, Box: mfaBox, Required: mfaRequired,
		Events: adapters.NewOutboxEnqueuer(), Attempts: adapters.NewMfaAttemptBudgetPG(pool, tx, mfaAttemptLimit(cfg.RateLimit)), Codes: mfaCodes, Strikes: adapters.NewMfaChallengeStrikesPG(pool, tx),
		NewFactorID: func() string { return ids.NewV7().String() }, Rand: crand.Reader,
		Log: slog.Default(), RequestID: httpmw.CorrelationIDFromContext,
	})
	// The sign-in captcha (ADR 0093): the challenge is served whenever a key is set, and a
	// sign-in must solve one only in `required` mode.
	var signInCaptcha *command.SignInCaptcha
	if cfg.Identity.CaptchaKey != "" {
		signInCaptcha = command.NewSignInCaptcha(cfg.Identity.CaptchaKey, adapters.NewUsedCaptchas(hybridCache, slog.Default(), now), now)
	}
	if cfg.Identity.SignInCaptcha == config.CaptchaRequired {
		if signInCaptcha == nil {
			return IdentityWiring{}, config.ErrMissingCaptchaKey
		}
		login = login.WithCaptcha(signInCaptcha)
	}

	return IdentityWiring{
		ArgonGate:      argonGate,
		BulkImport:     tokenAttempts.bulkImport,
		Issuer:         issuer,
		StampCache:     stampCache,
		StampValidator: stampValidator,
		Janitor:        janitor,
		Families:       families,
		Persons:        persons,
		MfaFactors:     mfaStore,
		MfaBox:         mfaBox,
		App: app.Application{
			Commands: app.Commands{
				RegisterTenant: command.NewRegisterTenantHandler(tx, tenants, persons, memberships, roles, families, logins, newStamp, now, newTenantID, newPersonID, newMembershipID).WithArgonGate(argonGate).WithBreachChecker(breachChecker).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				Login:         login,
				SignInCaptcha: signInCaptcha,
				ChooseCompany: login.NewChooseCompany(tokenAttempts.companyChoice),
				// ADR 0079: a signed-in person moves their one session to another company, on the
				// same per-person company_choice budget.
				SwitchCompany:         login.NewSwitchCompany(tokenAttempts.companyChoice),
				MfaLogin:              login.NewMfaLogin(),
				MfaEnrolment:          login.NewMfaEnrolment(),
				MfaEnrolmentConfirm:   login.NewMfaEnrolmentConfirm(),
				StepUp:                login.NewStepUp(),
				MeMfaEnrolment:        login.NewMeMfaEnrolment(),
				MeMfaEnrolmentConfirm: login.NewMeMfaEnrolmentConfirm(),
				MfaRecoveryCodes:      login.NewMfaRecoveryCodes(),
				MfaReset:              command.NewMfaResetHandler(personChangeGuard, memberships, logins, families, mfaFactors, mfaCodes, adapters.NewOutboxEnqueuer(), now, newStamp).WithStepUp(command.StepUpGate{Factors: mfaFactors, Required: mfaRequired}),
				Refresh: command.NewRefreshHandler(families, persons, logins, memberships, tenants, permResolver, issuer, tokenAttempts.refresh, now, cfg.Refresh.AbsoluteTTL, cfg.Refresh.SlidingTTL, cfg.Refresh.GraceWindow, successorKey,
					newTokenID),
				Logout:            command.NewLogoutHandler(families, persons, tx, now),
				SavePreferences:   command.NewSavePreferencesHandler(preferences, now),
				ChangePassword:    command.NewChangePasswordHandler(persons, logins, families, tenants, tx, breachChecker, changePasswordAttempts, now, newStamp).WithArgonGate(argonGate),
				RevokeSession:     command.NewRevokeSessionHandler(families, persons, tx, now),
				RevokeAllSessions: command.NewRevokeAllSessionsHandler(families, persons, tx, now),

				UpdateTenantProfile:            command.NewUpdateTenantProfileHandler(tenants, now),
				UpdateTenantStatutory:          command.NewUpdateTenantStatutoryHandler(tenants, now),
				AddDrugLicence:                 command.NewAddDrugLicenceHandler(licences, newDrugLicenceID, now),
				EditDrugLicence:                command.NewEditDrugLicenceHandler(licences, now),
				SetDrugLicenceActive:           command.NewSetDrugLicenceActiveHandler(licences, now),
				UpdateTenantAdminContact:       command.NewUpdateTenantAdminContactHandler(tenants, now),
				UpdateTenantSettings:           command.NewUpdateTenantSettingsHandler(tenants, now),
				UpdateTenantDisplayPreferences: command.NewUpdateTenantDisplayPreferencesHandler(tenants, now),
				SuspendTenant:                  command.NewSuspendTenantHandler(tenants, memberships, now),
				ActivateTenant:                 command.NewActivateTenantHandler(tenants, now),

				UpdateUserProfile: command.NewUpdateUserProfileHandler(tx, authorityLock, memberships, roles, persons, now),
				SetEmployment:     command.NewSetEmploymentHandler(tx, authorityLock, memberships, roles, persons, now),
				SwitchOffUser:     command.NewSwitchOffUserHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, emailChanges.Leavers, now),
				MarkMemberLeft:    markMemberLeft,
				RetryHandover:     retryHandover,
				// A reactivation issues a fresh temporary password, on the reset budget (ADR 0078, RR2-C1;
				// the budget is required, re-review 3 N5).
				ReactivateUser: command.NewReactivateUserHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, families, tenants, tokenAttempts.adminPasswordReset, now).
					WithArgonGate(argonGate).WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				// ADR 0079: switched-off members back in bulk, one attempt a call on its own budget.
				ActivateUsers: command.NewActivateUsersHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, families, tenants, tokenAttempts.userActivation, now).
					WithArgonGate(argonGate).WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				AssignUserRole:                 command.NewAssignUserRoleHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, emailChanges.Rerouter, now),
				RevokeUserRole:                 command.NewRevokeUserRoleHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				ReplaceUserPermissionOverrides: command.NewReplaceUserPermissionOverridesHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				AssignUserManager:              command.NewAssignUserManagerHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now),
				RemoveUserManager:              command.NewRemoveUserManagerHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now),
				TransferReports:                command.NewTransferReportsHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now, func() string { return ids.NewV7().String() }),
				// The new membership's login gets the typed initial password (ADR 0078, RR-C1; ADR 0079 amendment).
				CreateUser: command.NewCreateUserHandler(tx, persons, memberships, tenants, families, logins, newStamp, tokenAttempts.createUser, now, newPersonID, newMembershipID).WithAuthority(authorityLock, roles).WithReportingHistory(reportingHistory).WithArgonGate(argonGate).WithBreachChecker(breachChecker).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),

				ImportMembers: command.NewImportMembersHandler(tx, persons, memberships, roles, reportingHistory, authorityLock,
					adapters.NewOutboxEnqueuer(), now, newPersonID, newMembershipID, ids.NewV7),

				CreateRole:             command.NewCreateRoleHandler(tx, authorityLock, memberships, roles, persons, roleHierarchyEdges, now, newRoleID, newRoleHierarchyEdgeID),
				UpdateRole:             command.NewUpdateRoleHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				DeactivateRole:         command.NewDeactivateRoleHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				ReactivateRole:         command.NewReactivateRoleHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				ReplaceRolePermissions: command.NewReplaceRolePermissionsHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				GrantRolePermission:    command.NewGrantRolePermissionHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				RevokeRolePermission:   command.NewRevokeRolePermissionHandler(tx, authorityLock, memberships, roles, persons, logins, newStamp, now),
				SetRoleParent:          command.NewSetRoleParentHandler(tx, authorityLock, memberships, roles, persons, roleHierarchyEdges, now, newRoleHierarchyEdgeID), // ADR 0058

				GlobalSuspendPerson:        command.NewGlobalSuspendPersonHandler(personChangeGuard, persons, now),
				LiftPersonGlobalSuspension: command.NewLiftPersonGlobalSuspensionHandler(persons, now),
				UpdatePersonProfile:        command.NewUpdatePersonProfileHandler(persons, now),

				CreateImpersonationSession: command.NewCreateImpersonationSessionHandler(impersonationStore, tx, adapters.NewOutboxEnqueuer(), tenants, issuer, now, newSessionID).
					WithStepUp(command.StepUpGate{Factors: mfaFactors, Required: mfaRequired}),
				EndImpersonationSession: command.NewEndImpersonationSessionHandler(impersonationStore, tx, adapters.NewOutboxEnqueuer(), now),

				// Permission-elevation approval workflow (ADR 0055).
				RequestPermissionElevation: command.NewRequestPermissionElevationHandler(permissionRequests, memberships, now, newPermissionRequestID),
				ApprovePermissionRequest:   command.NewApprovePermissionRequestHandler(tx, authorityLock, permissionRequests, memberships, roles, persons, logins, newStamp, now, newOverrideID),
				DenyPermissionRequest:      command.NewDenyPermissionRequestHandler(tx, authorityLock, permissionRequests, memberships, roles, persons, now),
				CancelPermissionRequest:    command.NewCancelPermissionRequestHandler(tx, authorityLock, permissionRequests, now),

				AuthorizePermissionRequestView:  command.NewAuthorizePermissionRequestViewHandler(tx, permissionRequests, memberships, roles, persons, now),
				ListDecidablePermissionRequests: command.NewListDecidablePermissionRequestsHandler(tx, permissionRequests, memberships, roles, persons, now),

				// Admin-managed sign-in (ADR 0078).
				// The reset and email-change budgets are per acting person; the temporary
				// password lives cfg.Identity.TemporaryPasswordTTL.
				AdminResetPassword: command.NewAdminResetPasswordHandler(personChangeGuard, persons, logins, newStamp, families, tenants, tokenAttempts.adminPasswordReset, now).
					WithArgonGate(argonGate).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				PlatformResetPassword: command.NewPlatformResetPasswordHandler(personChangeGuard, memberships, persons, logins, newStamp, families, tenants, tokenAttempts.adminPasswordReset, now).
					WithArgonGate(argonGate).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				ChangeUserEmail:                 command.NewChangeUserEmailHandler(personChangeGuard, memberships, persons, logins, newStamp, families, emailChangeRequests, tokenAttempts.emailChange, now, newPersonID),
				ChangePersonEmail:               command.NewChangePersonEmailHandler(personChangeGuard, memberships, persons, logins, newStamp, families, emailChangeRequests, tokenAttempts.emailChange, now),
				CreateEmailChangeRequest:        emailChanges.NewCreate(tokenAttempts.emailChange),
				CancelEmailChangeRequest:        emailChanges.Cancel,
				DecideEmailChangeRequest:        emailChanges.Decide,
				StaffDecideEmailChangeRequest:   emailChanges.DecideAsStaff,
				AuthorizeEmailChangeRequestView: emailChanges.Authorize,
				SavedViews: command.NewSavedViewCommands(tx, savedViews, savedViews, savedViews.Defaults(), reportingTree, savedViewLists,
					func() savedview.ID { return savedview.ID(ids.NewV7().String()) }, now),
			},
			Queries: app.Queries{
				ListSessions:   query.NewListSessionsHandler(families),
				CompanyChoices: query.NewCompanyChoicesHandler(issuer, authRouter, tokenAttempts.companyChoice),
				GetMyCompanies: query.NewGetMyCompaniesHandler(authRouter, families),
				GetPreferences: query.NewGetPreferencesHandler(preferences),
				MfaStatus:      query.NewMfaStatusHandler(mfaFactors, mfaRequired),
				GetCapabilities: query.NewCachedGetCapabilitiesHandler(
					query.NewGetCapabilitiesHandler(persons, memberships, roles),
					hybridCache,
					memberships,
				),
				GetOwnPasswordPolicy:      query.NewGetOwnPasswordPolicyHandler(tenants),
				GetTenant:                 query.NewGetTenantHandler(tenants, licences, now),
				GetTenantBySlug:           query.NewGetTenantBySlugHandler(tenants, licences, now),
				GetUser:                   query.NewGetUserHandler(memberships, persons),
				GetUserOverrides:          query.NewGetUserOverridesHandler(memberships, roles, persons, now),
				GetReportingHistory:       query.NewGetReportingHistoryHandler(memberships, reportingHistory),
				GetHandover:               query.NewGetHandoverHandler(memberHandovers, now),
				GetHandovers:              query.NewGetHandoversHandler(memberHandovers, now),
				HandoverPreview:           query.NewHandoverPreviewHandler(markMemberLeft, permissionRequests),
				ResolveMemberNames:        query.NewResolveMemberNamesHandler(adapters.NewMemberNamesPG(pool, tx)),
				SearchMembers:             query.NewSearchMembersHandler(adapters.NewMemberSearchPG(pool, tx), NewProductionHierarchyReader(tx)),
				ListUsers:                 query.NewListUsersHandler(memberships, persons),
				ListUsersPaged:            query.NewListUsersPagedHandler(memberships, persons),
				CountUsersByStatus:        query.NewCountUsersByStatusHandler(memberships),
				GetRole:                   query.NewGetRoleHandler(roles, roleHierarchyEdges),
				ListRoles:                 query.NewListRolesHandler(roles, roleHierarchyEdges),
				CountRoleHolders:          query.NewCountRoleHoldersHandler(adapters.NewRoleHoldersPG(pool, tx)),
				GetPerson:                 query.NewGetPersonHandler(persons),
				GetPersonByEmail:          query.NewGetPersonByEmailHandler(persons),
				ListPersonMemberships:     query.NewListPersonMembershipsHandler(memberships, persons, query.WithCompanies(companyDirectory)),
				ListTenantsPage:           query.NewListTenantsPageHandler(tenants, licences, now),
				ListImpersonationSessions: query.NewListImpersonationSessionsHandler(impersonationStore, tenants),
				PlatformStats: query.NewCachedPlatformStatsHandler(
					query.NewPlatformStatsHandler(statsReader),
					hybridCache,
				),
				Search: query.NewCachedSearchHandler(
					query.NewSearchHandler(searchIndex),
					hybridCache,
				),
				ListAuditEventsByTenant: query.NewListAuditEventsByTenantHandler(auditReader, query.WithActors(actorDirectory)),
				ListPlatformAccess:      query.NewListPlatformAccessHandler(auditReader, query.WithActors(actorDirectory), query.WithCompanies(companyDirectory)),
				ListAuditEventsByUser:   query.NewListAuditEventsByUserHandler(auditReader, query.WithActors(actorDirectory)),

				// Permission-elevation approval workflow (ADR 0055).
				GetPermissionRequest:     query.NewGetPermissionRequestHandler(permissionRequests),
				ListMyPermissionRequests: query.NewListMyPermissionRequestsHandler(permissionRequests),

				// Email-change requests (ADR 0078).
				GetEmailChangeRequest:        query.NewGetEmailChangeRequestHandler(emailChangeRequests),
				ListMyEmailChangeRequests:    query.NewListMyEmailChangeRequestsHandler(emailChangeRequests),
				ListStaffEmailChangeRequests: query.NewListStaffEmailChangeRequestsHandler(emailChangeRequests),

				OldestDecidablePermissionRequests: query.NewOldestDecidablePermissionRequestsHandler(tx, permissionRequests, authorityReads, now),
				DecidableEmailChangeRequests:      query.NewDecidableEmailChangeRequestsHandler(tx, emailChangeRequests, authorityReads, now),

				CompanyGST:                  query.NewCompanyGSTHandler(tenants),
				CompanyName:                 query.NewCompanyNameHandler(tenants),
				CompanyProfile:              query.NewCompanyProfileHandler(tenants),
				CompanyGaps:                 query.NewCompanyGapsHandler(tenants, licences, now),
				CompanyLicences:             query.NewCompanyLicencesHandler(licences, now),
				ValidLicences:               query.NewValidLicencesHandler(licences),
				IsCurrentMember:             query.NewIsCurrentMemberHandler(reportingTree),
				Ancestors:                   query.NewAncestorsHandler(reportingTree),
				RankedHolders:               query.NewRankedHoldersHandler(permissionHolders),
				ActiveHoldersOf:             query.NewActiveHoldersOfHandler(permissionHolders),
				MayWork:                     query.NewMayWorkHandler(adapters.NewWorkMembers(memberships, permResolver)),
				TargetPeople:                query.NewTargetPeopleHandler(adapters.NewMemberRolesPG(pool, tx)),
				EmailChangeApprovers:        query.NewEmailChangeApproversHandler(adapters.NewEmailChangeApproverFacts(permissionHolders, tenants)),
				SignedInElsewhereRecipients: query.NewSignedInElsewhereRecipientsHandler(adapters.NewSignedInElsewhereFacts(permissionHolders, memberships, persons)),
				SavedViews:                  query.NewSavedViewsHandler(savedViews, savedViews.Defaults(), reportingTree, savedViewLists),
			},
		},
	}, nil
}

// MfaSecretBox builds the MFA keyring box (config Identity.MfaKeys, the front key seals). Production
// requires the keyring (config.Validate); only development and test may run with an empty one, which gets a random key of this process,
// with a WARN: every factor enrolled under it is unreadable after a restart.
func MfaSecretBox(cfg config.AppConfig) (*adapters.MfaSecretBox, error) {
	ring, err := cfg.Identity.MfaKeyring()
	if err != nil {
		return nil, err
	}
	keys := make([]adapters.MfaKey, len(ring))
	for i, k := range ring {
		keys[i] = adapters.MfaKey{ID: k.ID, Secret: k.Key}
	}
	if len(keys) == 0 {
		if !config.EphemeralMfaKeyAllowed(cfg.Env) {
			return nil, config.ErrMissingMfaKeys
		}
		slog.Warn("LEADKART_IDENTITY__MFA_KEYS is not set: second factors are sealed under a random key of this process and are lost at restart. Required in production.")
		key := make([]byte, 32)
		if _, err := crand.Read(key); err != nil {
			return nil, fmt.Errorf("mfa: ephemeral key: %w", err)
		}
		keys = []adapters.MfaKey{{ID: "ephemeral", Secret: key}}
	}
	box, err := adapters.NewMfaSecretBox(keys)
	if err != nil {
		return nil, fmt.Errorf("mfa secret box: %w", err)
	}
	return box, nil
}

// StaffMfaRequired reads the staff MFA mode failing closed (review sec2 M-3): only the exact value
// "optional" relaxes it; an empty or unknown value is required, never optional.
func StaffMfaRequired(cfg config.AppConfig) bool {
	return cfg.Identity.StaffMfa != config.StaffMfaOptional
}

// mfaAttemptLimit is the per-person budget of the second-factor routes (RateLimit.Mfa), kept in
// identity.mfa_attempt_budgets so every replica spends one budget (round 2 item 2); a challenge's own
// code attempts are counted on its row (identity.mfa_challenges, review sec2 M-1). Partial test configs
// take the default; Validate guarantees it in production.
func mfaAttemptLimit(rl config.RateLimitConfig) adapters.MfaAttemptLimit {
	l := rl.Mfa
	if l.Burst == 0 {
		l = config.Defaults().RateLimit.Mfa
	}
	return adapters.MfaAttemptLimit{PerMinute: l.PerMinute, Burst: l.Burst}
}

// newDrugLicenceID mints a time-ordered licence id.
func newDrugLicenceID() companylicence.ID { return companylicence.ID(uuid.Must(uuid.NewV7()).String()) }

// savedViewLists is the closed set of lists a saved view may name, each with what its views may hold.
// It is read per call: the lists are sealed after the modules are wired.
func savedViewLists() (savedview.Lists, error) {
	keys, err := listregistry.SavedViewKeys()
	if err != nil {
		return nil, fmt.Errorf("saved view lists: %w", err)
	}
	lists := make(savedview.Lists, len(keys))
	for key, k := range keys {
		url := make(map[string]savedview.ValueAccepter, len(k.URL))
		for name, kind := range k.URL {
			url[name] = kind
		}
		lists[key] = savedview.List{URL: url, PageKeys: k.Page, Sorts: k.Sorts}
	}
	return lists, nil
}
