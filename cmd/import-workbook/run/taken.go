package run

import "context"

// The unique values a kind's rows take (the answers' takes: a customer's phone, a supplier's GSTIN, a
// product's SKU, a batch number under its product, an opening bill's natural key) are Go's to judge: the
// importer only carries them. A dry run lands nothing, so a later chunk cannot see what an earlier one
// would take; the importer sends back, per chunk, the values its rows take that an earlier chunk of the
// import took, with the row that took each first (assume_taken), and Go answers a repeat as it answers
// one inside a chunk. The commit does the same with what the earlier commits took, so both name the same
// first row.

// again sends rows [start, end) of k's dry run again, when its first answer says they take a value an
// earlier chunk took or when the chunk must be cut so that every value its rows take fits beside them (the
// commit carries the same rows and values): the chunk then ends earlier. It answers the chunk's end; on an
// error, end unchanged.
func (k *kindRun) again(ctx context.Context, l Lander, start, end int, fileName string, passed map[string]map[string]bool) (int, error) {
	for p := start; p < end; p++ {
		k.takes[p] = k.outcomes[p].Takes
	}
	req, cut, err := k.nextChunk(start, end, fileName, passed, k.takenCost)
	if err != nil {
		return end, err
	}
	req.AssumeTaken = k.assumeTaken(start, cut)
	if cut == end && req.AssumeTaken == nil {
		return end, nil
	}
	clear(k.outcomes[cut:end]) // the next chunk answers them
	if _, err := land(ctx, l, k, start, cut, req); err != nil {
		return end, err
	}
	return cut, nil
}

// takenCost is what row p may add to a request's assume_taken: each value it takes with the longest
// source key of the kind, and the number of values.
func (k *kindRun) takenCost(p int) (bytes, values int) {
	for _, v := range k.takes[p] {
		n, err := encodedLen(v)
		if err != nil {
			n = len(v) * 6 // every byte escaped: an over-count that still bounds it
		}
		bytes += n + len(`:,`) + k.keyLen
	}
	return bytes, len(k.takes[p])
}

// assumeTaken is the values rows [start, end) take that an earlier chunk of the pass took, each with the
// row that took it first; nil when there are none.
func (k *kindRun) assumeTaken(start, end int) map[string]string {
	var out map[string]string
	for p := start; p < end; p++ {
		for _, v := range k.takes[p] {
			if key, ok := k.taken[v]; ok {
				if out == nil {
					out = map[string]string{}
				}
				out[v] = key
			}
		}
	}
	return out
}

// keepTaken records what rows [start, end) took, as their latest answer says, for the later chunks of the
// pass: a value an earlier row took keeps that row.
func (k *kindRun) keepTaken(start, end int) {
	for p := start; p < end; p++ {
		for _, v := range k.outcomes[p].Takes {
			if _, ok := k.taken[v]; !ok {
				k.taken[v] = k.payload[p][memberSourceKey]
			}
		}
	}
}
