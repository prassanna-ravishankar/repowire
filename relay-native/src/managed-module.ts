// Wrangler keeps the specifier in the bundle. This import must be beside
// both Worker entrypoints so it resolves the same way in Vitest and workerd.
export const managedModule = { load: () => import("./gen/managed.mjs") };
