// Component compatibility shell only. The production App has one account
// directory; production navigation is exercised by account-directory.jsx and
// the native Go protocol fixtures. This host keeps older component stress
// scenarios focused on their mature dialogs, journals and policies.
import React from "react";
import { AppShell, useTheme } from "../src/components/shell.jsx";
import { useConsoleConnection } from "../src/hooks/consoleConnection.js";
import { InventoryPage } from "./legacy-inventory-page.jsx";
import { readLocalSetting, INVENTORY_TARGET_PREFERENCE_KEY } from "../src/lib/console.js";
import "../src/styles.css";

export function App() {
  const {token,features,connected}=useConsoleConnection();
  const [theme,setTheme]=useTheme();
  return <AppShell page="accounts" onNavigate={()=>{}} theme={theme} onThemeChange={setTheme} connected={connected} total={0}>
    <div data-test-legacy-inventory-components>
      <InventoryPage token={token} available={features.credentialInventory} active
        target={readLocalSetting(INVENTORY_TARGET_PREFERENCE_KEY)==="sub2api"?"sub2api":"cpa"}
        onGuardChange={()=>{}} onConfigure={()=>{}}/>
    </div>
  </AppShell>;
}
