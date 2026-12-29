// The settings slice of the library form controller. This fork keeps one
// monolithic useLibraryForm hook (see useLibraryForm.ts); upstream split
// the settings concerns into their own hook. Setup screens import the
// controller type from here.
export type { LibraryFormController as LibrarySettingsController } from "./useLibraryForm";
