# TDL test ledger: crm (ADR 0062)

path | verdict | reason | where proven now
--- | --- | --- | ---
internal/crm/app/arch_test.go | keep | architecture gate | here
internal/crm/app/command/add_lead_note_test.go | keep (trimmed) | scope and terminal rules live in app; glue/body cases dropped | body rules: domain/leadnote TestNew_Refusals
internal/crm/app/command/assign_lead_test.go | keep | orchestration: eligibility, scope, history | here
internal/crm/app/command/bulk_assign_leads_test.go | keep | orchestration | here
internal/crm/app/command/bulk_lead_changes_test.go | keep | per-row outcomes, scope | here
internal/crm/app/command/cancel_lost_lead_reminders_test.go | keep | orchestration | here
internal/crm/app/command/cancel_reminder_test.go | delete | load-method-save glue | domain/reminder TestCancel_*; scope: reschedule scope test + ports
internal/crm/app/command/create_reminder_test.go | keep (trimmed) | lead-state and duplicate rules live here | input rules: domain TestFactory_RejectsInvalidInput, TestNewManualReminder_RequiresCreatedBy
internal/crm/app/command/fakes_test.go | keep | shared fakes; took seedLead/fixedSeed | -
internal/crm/app/command/import_customer_owners_test.go | keep | orchestration | here
internal/crm/app/command/import_customers_test.go | keep (trimmed) | dropped constructor-panic test | here
internal/crm/app/command/import_follow_ups_test.go | keep | orchestration | here
internal/crm/app/command/import_leads_test.go | keep | orchestration | here
internal/crm/app/command/ingest_purchased_lead_test.go | keep + move | idempotency, attach, assignment; registration-assignee rule moved down | domain/crmlead TestNewFromPurchaseSnapshot_AssignedRegistrationCarriesAssignee
internal/crm/app/command/lead_transitions_test.go | delete | glue (scope guard + one domain method) | domain/crmlead; scope/terminal: TestBulkStage_SkipsUnseenAndTerminal, ports TestSingleLeadRoutes_AssigneeOnlyUnlessReadAllOrOperator
internal/crm/app/command/log_call_test.go | keep (trimmed) | terminal, scope-in-tx rules | domain/calllog for factory rules
internal/crm/app/command/manual_lead_test.go | keep (trimmed) | directory, eligibility, duplicate phone | domain TestNewManual_NeedsAValidPincode, TestUpdateProfile_ChangesOnlyWhatIsSentAndStampsWho
internal/crm/app/command/mark_reminder_sent_test.go | delete | glue | domain/reminder TestMarkSent_*; scope: reschedule scope test + ports
internal/crm/app/command/member_handover_test.go | keep | orchestration | here
internal/crm/app/command/reschedule_reminder_test.go | keep (1 test) | scope answered before anything else | domain TestReminder_RescheduleOnlyPendingAndForward; 409: ports/crm_reschedule_integration_test
internal/crm/app/command/route_lead_test.go | keep | routing decisions | here
internal/crm/app/command/set_distribution_rules_test.go | keep | validation against directory | here
internal/crm/app/jobs/custody_refresh_test.go | keep | orchestration | here
internal/crm/app/jobs/custody_test.go | keep (trimmed) | duplicate inactive-member case dropped | custody_refresh table
internal/crm/app/jobs/mature_lead_scan_test.go | keep | job logic | here
internal/crm/app/jobs/reminder_due_scan_test.go | keep | job logic | here
internal/crm/app/query/closed_reminders_test.go | delete | forwarding query | adapters/reminder_closed_integration_test; ports http_history_test
internal/crm/app/query/distribution_rules_test.go | keep | own logic | here
internal/crm/app/query/follow_ups_test.go | keep (trimmed) | contact join, bucketing, scope | adapters follow-up tests for filtering
internal/crm/app/query/history_test.go | delete | forwarding query | ports TestLeadHistoryReads_FollowTheLeadsScope (keyset paging order of call log / assignment history: no DB proof found)
internal/crm/app/query/lead_address_facts_test.go | delete | forwarding | adapters/lead_address_facts_integration_test
internal/crm/app/query/lead_history_test.go | delete | forwarding | adapters history integration tests
internal/crm/app/query/lead_notes_test.go | delete | forwarding | adapters/lead_notes_integration_test
internal/crm/app/query/lead_party_test.go | keep (trimmed) | unassigned/missing/blank answers | removed cases: forwarding
internal/crm/app/query/leads_by_phone_test.go | delete | forwarding | adapters/lead_directory_integration_test
internal/crm/app/query/leads_test.go | keep (trimmed) | list filter and scope logic; GetLead glue dropped | here
internal/crm/app/query/reminder_assignments_test.go | delete | forwarding | adapters reminder history integration tests
internal/crm/domain/assignmenthistory/entry_test.go | keep | domain rules | here
internal/crm/domain/calllog/calllog_test.go | keep | domain rules | here
internal/crm/domain/crmlead/billing_validation_test.go | keep | domain rules | here
internal/crm/domain/crmlead/crmlead_test.go | keep + added | domain rules | here (new registration-assignee proof)
internal/crm/domain/crmlead/crmleadtest/fake_repository_test.go | keep | fake contract | here
internal/crm/domain/crmlead/import_test.go | keep | domain rules | here
internal/crm/domain/crmlead/owner_test.go | keep | domain rules | here
internal/crm/domain/crmlead/profile_edit_test.go | keep | domain rules | here
internal/crm/domain/crmlead/purchase_link_test.go | keep | domain rules | here
internal/crm/domain/crmlead/source_test.go | keep | domain rules | here
internal/crm/domain/distribution/rules_test.go | keep | domain rules | here
internal/crm/domain/leadnote/leadnote_test.go | keep | domain rules | here
internal/crm/domain/reminder/reminder_test.go | keep | domain rules | here
internal/crm/domain/reminder/remindertest/fake_repository_test.go | keep | fake contract | here
internal/crm/integrationevents/arch_test.go | keep | architecture gate | here
internal/crm/integrationevents/mapping_test.go | keep | wire contract mapping | here
internal/crm/ports/dto_test.go | keep | error-to-problem mapping, text limits | here
internal/crm/ports/exports_http_test.go | keep | audit redaction, permission recheck | here
internal/crm/ports/http_bulk_changes_test.go | keep | parsing, result shape | here
internal/crm/ports/http_history_test.go | keep | route scope, paging parsing, wire | here
internal/crm/ports/http_listleads_test.go | keep | filter parsing, permission to scope | here
internal/crm/ports/http_manual_lead_test.go | keep | refusal mapping, permission | here
internal/crm/ports/http_reminders_test.go | keep | path id canonicalisation | here
internal/crm/ports/http_test.go | keep | per-route scope, wire, parsing | here
internal/crm/ports/import_http_test.go | keep | route wiring, permission gate | here
internal/crm/ports/listspecs_test.go | keep | cursor tenant binding | here
internal/crm/ports/route_registration_arch_test.go | keep | architecture gate | here
internal/crm/ports/route_spec_arch_test.go | keep | architecture gate | here
internal/crm/ports/testmain_test.go | keep | test infra | -
internal/crm/ports/subscribers/call_logged_test.go | keep (trimmed) | window/event mapping, lost lead ack; duplicate-delivery case dropped | app TestCreateReminder_CallbackDuplicateIsAcked
internal/crm/ports/subscribers/held_rows_released_test.go | keep | kind routing, tenant check, error classes | here
internal/crm/ports/subscribers/imported_lead_steps_test.go | keep | tenant check, filtering | here
internal/crm/ports/subscribers/lead_lost_test.go | keep | translation, double delivery | here
internal/crm/ports/subscribers/lead_projection_test.go | keep | skip rules, event wiring | here
internal/crm/ports/subscribers/lead_purchased_test.go | keep | frozen wire contract mapping, replay | here
internal/crm/ports/subscribers/membership_custody_test.go | keep | proves both events are wired | here
internal/crm/ports/subscribers/owner_relink_test.go | keep | filtering, routing, replay | here
internal/crm/ports/subscribers/reminder_lead_owner_test.go | keep (1 test) | replay-safe registration; forwarding cases dropped | here
internal/crm/adapters/assignment_version_integration_test.go | delete | version persistence duplicated | crm_lead_owner TestOwnerWaits_AHandAssignmentAndAClaimRace; manual_lead TestManualLead_CreateEditAndPhoneRefusal
internal/crm/adapters/crm_completeness_counts_pg_integration_test.go | keep | SQL mirror of the domain completeness rule | here
internal/crm/adapters/crm_lead_owner_integration_test.go | keep (trimmed) | dropped TestOwnerWaits_AHandAssignmentEndsTheWait | race test, same file
internal/crm/adapters/crm_lead_purchase_links_integration_test.go | keep | attach SQL; gained fresh-purchase replay + cross-company check | here
internal/crm/adapters/crm_lead_repository_pg_test.go | keep | outbox producer contract | here
internal/crm/adapters/distribution_explain_integration_test.go | keep | query plan gate | here
internal/crm/adapters/distribution_integration_test.go | keep | routing SQL, caps, awaiting-owner | here
internal/crm/adapters/orders_export_counts_explain_integration_test.go | keep | query plan gate | here
internal/crm/adapters/export_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/fixture_integration_test.go | keep | shared fixture; gained withTenantCtxFromString | here
internal/crm/adapters/fixwave_integration_test.go | keep (trimmed) | dropped stage filter and scope-of-nobody duplicates; test renamed TestReminderMove_LeavesItsTrailAndDropsTheStandIn | lead_list_filters stages; lead_batch; reminder_follow_ups_seeks / ListFollowUpsHonoursTheLeadScope
internal/crm/adapters/follow_up_scope_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/followupwalksqlgen/followupwalksqlgen_test.go | keep | only check of generator staleness/render | here
internal/crm/adapters/history_reads_explain_integration_test.go | keep | query plan gate | here
internal/crm/adapters/home_reminders_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/imported_call_log_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/imported_customer_integration_test.go | merge | PAN/email into TwoImportedCustomers; SourceKeyIsUnique into imported_lead; dropped APhoneAnEarlierChunkLandedIsTaken | same file phone tests; imported_lead AKeyIsUniquePerImportKind
internal/crm/adapters/imported_lead_integration_test.go | keep (merged in) | gained other-company key and ImportID assertions | here
internal/crm/adapters/lead_address_facts_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_batch_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_directory_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_handover_reads_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_list_filters_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_list_named_integration_test.go | keep | helper for list tests | here
internal/crm/adapters/lead_name_search_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_notes_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_owners_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_pool_source_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_projection_integration_test.go | keep (trimmed) | dropped TestNextFollowUp_NoPendingIsNull | RecomputeIgnoresEventOrder, same file
internal/crm/adapters/lead_reads_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_reads_pg_test.go | keep | unit: walk residual logic in adapter | here
internal/crm/adapters/lead_sorts_integration_test.go | keep (trimmed) | dropped PagesAcrossTheNullBoundary | OrderAndPagesAgree, same file
internal/crm/adapters/lead_walk_pg_test.go | keep | unit: city dedup in adapter | here
internal/crm/adapters/lead_walk_resume_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/lead_walks_explain_integration_test.go | keep | query plan gate | here
internal/crm/adapters/leadlistsgen/leadlistsgen_test.go | keep | only check of generator staleness/render | here
internal/crm/adapters/list_snapshot_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/manual_lead_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_closed_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_custody_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_custody_skip_locked_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_due_scan_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_follow_ups_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_follow_ups_many_leads_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_follow_ups_pg_test.go | keep | unit: adapter logic | here
internal/crm/adapters/reminder_follow_ups_seeks_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_follow_ups_ties_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_history_fk_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_lead_owner_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_lock_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_mine_paging_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/reminder_plans_integration_test.go | keep | query plan gate | here
internal/crm/adapters/staff_stamp_integration_test.go | keep | proves repository SQL (save/read, filters, paging, isolation or races) | here
internal/crm/adapters/subscriber_tenancy_integration_test.go | delete | messaging wiring + dedup, not this repo's SQL | internal/common/messaging router/inbox/pubsub tests; replay by natural key + cross-company in crm_lead_purchase_links
internal/crm/ports/crm_bulk_lead_integration_test.go | delete | database test in ports: bulk rules, scope skips, replay, limit | app/command/bulk_lead_changes_test.go; ports/http_bulk_changes_test.go
internal/crm/ports/crm_customer_master_integration_test.go | delete | database test in ports: create and edit of customer master columns | ports/http_manual_lead_test.go TestUpdateLead_TheCustomerColumnsAreEditable; domain/crmlead; adapters/manual_lead
internal/crm/ports/crm_follow_ups_import_integration_test.go | delete | database test in ports: held rows wait for the lead; last contact rises | app/command/import_follow_ups_test.go; ports/subscribers held_rows_released, lead_projection; service/component_test.go
internal/crm/ports/crm_follow_ups_integration_test.go | delete | database test in ports: today/overdue/upcoming tabs | adapters/reminder_follow_ups*; ports/http_listleads_test.go (reminder list)
internal/crm/ports/crm_handover_integration_test.go | delete | database test in ports: pool eligibility, leaver transfer; tasks scope | app/command/member_handover_test.go, assign/bulk_assign tests; adapters/lead_handover_reads; tasks/ports/scope_test.go and tasks/app
internal/crm/ports/crm_lead_list_integration_test.go | delete | database test in ports: filters, sorts, cursor key | ports/http_listleads_test.go; app/query/leads_test.go; adapters lead_list_filters, lead_sorts
internal/crm/ports/crm_lead_notes_integration_test.go | delete | database test in ports: write, list, replay, scope, no edit/delete | app/command/add_lead_note_test.go; ports/http_history_test.go; adapters/lead_notes; domain/leadnote
internal/crm/ports/crm_leads_import_integration_test.go | delete | database test in ports: dry run, commit, next step, held row, replay | app/command/import_leads_test.go; ports/import_http_test.go; subscribers imported_lead_steps; service/component_test.go
internal/crm/ports/crm_manual_lead_integration_test.go | delete | database test in ports: create, edit, pool, source, duplicate phone | app/command/manual_lead_test.go; ports/http_manual_lead_test.go; adapters/manual_lead
internal/crm/ports/crm_reschedule_integration_test.go | delete | database test in ports: reschedule answers the row and replays | app/command/reschedule_reminder_test.go; ports/http_reminders_test.go; common/idempotency
internal/crm/ports/crm_team_scope_integration_test.go | delete | database test in ports: team scope follows permissions | ports/http_listleads_test.go, http_test.go; app/query/leads_test.go
internal/crm/ports/customers_bulk_integration_test.go | delete | database test in ports: dry run, commit, rerun | app/command/import_customers_test.go; ports/import_http_test.go; adapters/crm_lead_repository_pg_test.go
internal/crm/ports/distribution_integration_test.go | delete | database test in ports: routing, first call, rules replay | app/command/route_lead_test.go; adapters/distribution; service/component_test.go
internal/crm/ports/export_http_test.go | delete | database test in ports: scope, owner names, row cap | ports/exports_http_test.go (new owner-name test, sabotage-checked); same list request as ports/http_listleads_test.go; common/tablehttp/export_test.go (cap)
internal/crm/ports/lifecycle_completion_integration_test.go | delete | database test in ports: leaver history stays visible; tasks hand over | ports/http_history_test.go; app/command/member_handover_test.go; tasks/ports/scope_test.go
internal/crm/ports/runtests_integration_test.go | delete | harness of the deleted database tests | -
internal/crm/ports/testmain_runtests_test.go | delete | harness of the deleted database tests | internal/crm/ports/testmain_test.go
internal/crm/service/component_test.go | new | one happy path per main journey: team works a lead, purchased lead routed with first call, imported leads bring notes and follow-ups | here

Helpers: internal/crm/crmtest/reminder_probes.go, the CRM probes in internal/host/hosttest/distribution.go and the CountDistributionPicks query are deleted (no user left).

Not proven anywhere (the deleted tests did not assert the first either):
- keyset page order of call-log and assignment history against a database;
- "only the assignee may act" is proven by app and ports tests only;
- no scope test for Reopen.
