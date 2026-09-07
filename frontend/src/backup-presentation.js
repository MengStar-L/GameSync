const VALID_AVAILABILITY = new Set(["available", "unavailable", "unknown"]);

export function backupPresentation(backup = {}) {
  let availability = String(backup.availability || "").trim().toLowerCase();
  if (!VALID_AVAILABILITY.has(availability)) {
    availability = backup.localExists || backup.cloudExists ? "available" : "unknown";
  }

  if (availability === "unavailable") {
    return {
      availability,
      sizeKnown: false,
      badgeLabel: "文件不可用",
      badgeTone: "err",
      canRestore: false,
      deleteLabel: "清理记录",
      cleanupOnly: true,
    };
  }
  if (availability === "unknown") {
    return {
      availability,
      sizeKnown: false,
      badgeLabel: "文件状态未知",
      badgeTone: "warn",
      canRestore: true,
      deleteLabel: "删除",
      cleanupOnly: false,
    };
  }
  return {
    availability,
    sizeKnown: true,
    badgeLabel: "",
    badgeTone: "",
    canRestore: true,
    deleteLabel: "删除",
    cleanupOnly: false,
  };
}
