package main

// This file has the icons. They need a Nerd Font. DOCKTERM_ICONS=off removes them.
// Each icon also exists in old versions of Nerd Fonts, so that you do not see empty boxes.

import "os"

var icons = os.Getenv("DOCKTERM_ICONS") != "off"

const (
	iconDocker     = "\uf308"
	iconContainers = "\uf1b3"
	iconImage      = "\uf24d"
	iconVolume     = "\uf0a0"
	iconNetwork    = "\uf0e8"
	iconBuild      = "\uf0ad"
	iconHub        = "\uf0ed"
	iconResources  = "\uf0e4"
	iconSearch     = "\uf002"
	iconOfficial   = "\uf058"
	iconDownload   = "\uf019"
	iconStar       = "\uf005"
	iconTag        = "\uf02b"
)

var tabIcons = map[string]string{
	tabOverview: "\uf05a", tabLogs: "\uf0f6", tabStats: "\uf080", tabShell: "\uf120", tabDatabase: "\uf1c0", tabSettings: "\uf013",
	tabCompose: "\uf1c9", tabDockerfile: iconDocker, tabTask: "\uf0ae", tabVersions: iconTag,
}

var imageIcons = map[string]string{
	"nginx": "\ue776", "node": "\ue718", "python": "\ue73c", "golang": "\ue724", "php": "\ue73d", "ruby": "\ue739",
	"openjdk": "\ue738", "eclipse-temurin": "\ue738", "rust": "\ue7a8", "ubuntu": "\uf31b", "debian": "\uf306", "alpine": "\uf300",
	"adminer": "\uf1c0", "mongo-express": "\ue7a4", "mailpit": "\uf0e0", "caddy": "\uf0ac", "traefik": "\uf0ac",
	"rabbitmq": "\uf0e0", "elasticsearch": iconSearch,
}

var databaseIcons = map[string]string{
	"PostgreSQL": "\ue76e", "MySQL": "\ue704", "MariaDB": "\ue704", "MongoDB": "\ue7a4", "Redis": "\ue76d",
}

// icon returns the icon with a space after it, or nothing if icons are off.
func icon(s string) string {
	if !icons || s == "" {
		return ""
	}
	return s + " "
}

func imageIcon(image string) string {
	if db := findDatabase(image); db != nil {
		return icon(databaseIcons[db.name])
	}
	return icon(first(imageIcons[imageBase(image)], "\uf1b2"))
}
