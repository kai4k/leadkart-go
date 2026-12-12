// Package leadcontact is the shared shape of a lead's contact, for a module that holds only a lead's
// id (Orders keeps customer_lead_id, nothing more) and learns who that lead is without reading CRM's
// schema: the contact name, city and phone for a page of ids in one batched call.
//
// It is the second shared lead question after [leadscope] (who a lead is assigned to). The CRM
// adapter answers it; each module that asks declares its own port (design 2026-12-12 §4.9) and the
// composition root hands it the CRM adapter. The reads are tenant-scoped and return only what the
// caller already holds ids for (a page the caller's scope has already admitted), so a name is never
// shown outside the scope that found the record.
package leadcontact

// Contact is the part of a lead a document list or a Home row shows: who it is, where, and how to call.
type Contact struct {
	Name string
	City string
	// PhoneE164 is "" when the lead has none (a customer a workbook import brought without one).
	PhoneE164 string
}
