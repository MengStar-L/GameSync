package steam

const (
	ManagementStateManaged    = "managed"
	ManagementStateHistorical = "historical"
	ManagementStateNone       = "none"

	AssociationSourceAppID      = "app-id"
	AssociationSourceLegacyPath = "legacy-path"
	AssociationSourceLegacyName = "legacy-name"
	AssociationSourceNone       = "none"

	AppTypeUnknown = "unknown"
)

type DiscoveryResult struct {
	Found                   bool            `json:"found"`
	SteamRoot               string          `json:"steamRoot,omitempty"`
	Items                   []DiscoveryItem `json:"items"`
	Warnings                []string        `json:"warnings"`
	SkippedManifests        int             `json:"skippedManifests"`
	ClassificationAvailable bool            `json:"classificationAvailable"`
}

type DiscoveryItem struct {
	AppID             string `json:"appId"`
	Name              string `json:"name"`
	AppType           string `json:"appType"`
	InstallDir        string `json:"installDir"`
	SizeOnDisk        int64  `json:"sizeOnDisk"`
	CoverPath         string `json:"coverPath"`
	ManagedGameID     string `json:"managedGameId,omitempty"`
	ManagementState   string `json:"managementState"`
	AssociationSource string `json:"associationSource"`
}

type ExecutableCandidate struct {
	Path         string `json:"path"`
	RelativePath string `json:"relativePath"`
}

// ManagedGame is the narrow, read-only view discovery needs from the catalog.
type ManagedGame struct {
	ID                 string
	Name               string
	SteamAppID         string
	InstallPath        string
	IsSteam            bool
	ManagementDisabled bool
}

type steamManifest struct {
	AppID          string
	Name           string
	InstallDirName string
	SizeOnDisk     int64
}

type installedApp struct {
	steamManifest
	InstallDir string
}
