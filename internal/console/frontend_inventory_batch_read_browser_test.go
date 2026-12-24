package console

import "testing"

func TestFrontendInventoryBatchReadInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-batch-read.jsx")
	inventoryBrowserScenario(t, assets, 1280, "light", nil)
}
