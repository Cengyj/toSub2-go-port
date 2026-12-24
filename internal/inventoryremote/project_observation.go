package inventoryremote

import (
	"context"

	"tosub2-go-port/internal/inventory"
)

type projectMarkersKey struct{}

// WithProjectMarkers requests identity evidence only for the supplied project
// upload markers. It retains prior selections without exposing a mutable map
// to callers. Full project-source observations remain unchanged.
func WithProjectMarkers(ctx context.Context, markers []string) context.Context {
	if ctx.Value(projectSourcesKey{}) == true {
		return ctx
	}
	prior, _ := ctx.Value(projectMarkersKey{}).(map[string]struct{})
	var selected map[string]struct{}
	for _, marker := range markers {
		if !inventory.ValidProjectMarker(marker) {
			continue
		}
		if _, exists := prior[marker]; exists {
			continue
		}
		if selected == nil {
			selected = make(map[string]struct{}, len(prior)+len(markers))
			for key := range prior {
				selected[key] = struct{}{}
			}
		}
		selected[marker] = struct{}{}
	}
	if len(selected) == 0 {
		return ctx
	}
	return context.WithValue(ctx, projectMarkersKey{}, selected)
}

func wantsProjectMarker(ctx context.Context, marker string) bool {
	if !inventory.ValidProjectMarker(marker) {
		return false
	}
	if ctx.Value(projectSourcesKey{}) == true {
		return true
	}
	selected, _ := ctx.Value(projectMarkersKey{}).(map[string]struct{})
	_, found := selected[marker]
	return found
}
