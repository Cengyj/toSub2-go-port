package console

import "testing"

func TestFrontendInventoryManualProgressInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-manual-progress.jsx")
	for _, scenario := range []struct {
		name  string
		width int
	}{{"held-post", 1280}, {"lost-response", 390}, {"interrupted-readback", 720}, {"late-claim", 840}, {"late-claim-reopen", 960}} {
		t.Run(scenario.name, func(t *testing.T) {
			inventoryBrowserScenario(t, assets, scenario.width, "light", nil)
		})
	}
}
