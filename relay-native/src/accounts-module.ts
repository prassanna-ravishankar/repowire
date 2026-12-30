// Keep the lazy specifier beside the Worker entry point.
export const accountsModule = { load: () => import("./gen/accounts.mjs") };
