import { Cable, KeyRound, Palette } from "lucide-react";
import { ThemeSettings } from "@groot/shell/components/ThemeSettings";
import { Settings, type SettingsSection } from "@groot/shell/pages/settings/Settings";
import { GithubSettings } from "./GithubSettings";
import { PasswordSettings } from "./PasswordSettings";

const SECTIONS: SettingsSection[] = [
  {
    id: "github",
    label: "GitHub",
    group: "tiny-ci",
    icon: Cable,
    description: "The GitHub App that brings jobs in: create, install, disconnect.",
    keywords: ["github app", "manifest", "install", "webhook", "repository", "connect"],
    items: [
      { label: "Create GitHub App" },
      { label: "Install or choose repositories", keywords: ["installation"] },
    ],
    element: <GithubSettings />,
  },
  {
    id: "password",
    label: "Admin password",
    group: "tiny-ci",
    icon: KeyRound,
    description: "The one password that signs in to this tiny-ci.",
    keywords: ["password", "sign in", "admin", "change"],
    items: [{ label: "Change password" }],
    element: <PasswordSettings />,
  },
  {
    id: "appearance",
    label: "Appearance",
    group: "Personal",
    icon: Palette,
    description: "How tiny-ci looks on this device.",
    keywords: ["theme", "dark", "light", "system"],
    items: [{ label: "Theme", description: "Light, dark or system" }],
    element: <ThemeSettings />,
  },
];

export function TinyCiSettingsPage() {
  return <Settings sections={SECTIONS} />;
}
