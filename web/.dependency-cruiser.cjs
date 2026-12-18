// Design section 5, Web UI: the folder import table. Tests and src/test are
// test support and may reach any layer.
const notTest = "\\.test\\.tsx?$|^src/test/";

const layer = (name, from, forbidden) => ({
  name,
  severity: "error",
  from: { path: from, pathNot: notTest },
  to: { path: forbidden },
});

module.exports = {
  forbidden: [
    { name: "no-circular", severity: "error", from: {}, to: { circular: true } },
    {
      name: "not-to-unresolvable",
      severity: "error",
      from: {},
      to: { couldNotResolve: true },
    },
    layer("routes-not-app", "^src/routes/", "^src/app/"),
    layer("features-jobs", "^src/features/jobs/", "^src/(routes|app)/"),
    layer("api", "^src/api/", "^src/(routes|features|app)/|^src/shared/(?!config/)"),
    layer("shared", "^src/shared/", "^src/(app|routes|features|api|test)/"),
    {
      name: "route-folder-is-private",
      comment: "A route's -folder belongs to that route alone.",
      severity: "error",
      from: { path: "^src/routes/(-[^/]+)/", pathNot: notTest },
      to: { path: "^src/routes/-", pathNot: "^src/routes/$1/" },
    },
    layer("root-has-no-folder", "^src/routes/__root\\.tsx$", "^src/routes/-"),
    layer("status-route-folder", "^src/routes/index\\.tsx$", "^src/routes/-(?!status/)"),
    layer("history-route-folder", "^src/routes/history\\.tsx$", "^src/routes/-(?!history/)"),
    layer("settings-route-folder", "^src/routes/settings\\.tsx$", "^src/routes/-(?!settings/)"),
  ],
  options: {
    doNotFollow: { path: "node_modules" },
    exclude: { path: "^src/api/generated/|route-tree\\.gen\\.ts$" },
    tsConfig: { fileName: "tsconfig.json" },
    enhancedResolveOptions: {
      extensions: [".ts", ".tsx", ".js"],
      conditionNames: ["browser", "import", "types", "default"],
      exportsFields: ["exports"],
    },
  },
};
