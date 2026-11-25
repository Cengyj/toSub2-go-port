package console

import (
	"fmt"
	"testing"
)

func TestFrontendInventoryRemovalInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-removal.jsx")
	for _, scenario := range []struct {
		width int
		theme string
	}{{1280, "light"}, {390, "dark"}} {
		t.Run(fmt.Sprintf("%d/%s", scenario.width, scenario.theme), func(t *testing.T) {
			inventoryBrowserScenario(t, assets, scenario.width, scenario.theme, nil)
		})
	}
}
