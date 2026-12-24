package ports

import "github.com/leadkart/leadkart-go/internal/search/app/query"

type recordSearchResponse struct {
	Groups     []recordGroupDTO `json:"groups"`
	HasPartial bool             `json:"has_partial"`
}

type recordGroupDTO struct {
	Kind string         `json:"kind"`
	Hits []recordHitDTO `json:"hits"`
}

type recordHitDTO struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	ParentID string `json:"parent_id,omitempty"`
}

func toDTO(r query.Records) recordSearchResponse {
	out := recordSearchResponse{Groups: []recordGroupDTO{}, HasPartial: r.Partial}
	for _, g := range r.Groups {
		dto := recordGroupDTO{Kind: g.Kind}
		for _, h := range g.Hits {
			dto.Hits = append(dto.Hits, recordHitDTO(h))
		}
		out.Groups = append(out.Groups, dto)
	}
	return out
}
