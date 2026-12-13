package supplier

// Draft is a supplier about to be live, as [GSTINClashes] judges it: the key its row came under (an
// import's; empty for one entered by hand), its GSTIN, and whether it will be active.
type Draft struct {
	// Key names the draft in a clash an earlier draft of the same batch causes.
	Key string
	// GSTIN is the draft's GSTIN, as [New] and [NewImported] keep it (upper case); empty for none.
	GSTIN string
	// Active is false for a supplier made inactive: it never clashes and never blocks a later draft,
	// because the unique index is WHERE is_active.
	Active bool
	// Refused marks a draft that will not land for another reason: it still clashes with a live
	// supplier, but it claims its GSTIN for no later draft.
	Refused bool
}

// Clash is why a draft's GSTIN is taken: a live supplier of the company holds it (Live), or an earlier
// draft of the same batch, named by its Key, claims it. Exactly one is set.
type Clash struct {
	Live     ID
	FirstKey string
}

// GSTINClashes is the one rule "one live supplier per GSTIN" (design 2026-12-12 §4.4), for a batch of
// drafts against the company's live suppliers (live: GSTIN to supplier id). It answers the drafts that
// clash, by draft index. A hand-made supplier is a batch of one, and the unique index stays the backstop
// for a race; an import's chunk is a batch of its rows, where the first active draft of a GSTIN wins.
func GSTINClashes(drafts []Draft, live map[string]ID) map[int]Clash {
	out := map[int]Clash{}
	firstOf := map[string]string{} // a GSTIN → the key of the earliest draft that claims it
	for i, d := range drafts {
		if !d.Active || d.GSTIN == "" {
			continue
		}
		if id, ok := live[d.GSTIN]; ok {
			out[i] = Clash{Live: id}
			continue
		}
		if key, ok := firstOf[d.GSTIN]; ok {
			out[i] = Clash{FirstKey: key}
			continue
		}
		if !d.Refused {
			firstOf[d.GSTIN] = d.Key
		}
	}
	return out
}
