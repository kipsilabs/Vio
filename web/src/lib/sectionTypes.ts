export const FILTER_SECTION_TYPES = new Set(["genre", "custom_filter"]);

/** The On Now row kind: Live TV cards, read by the web itself rather than
 * the server's section reads. */
export const TV_ON_NOW_TYPE = "tv_on_now";

/** Whether rows of this kind carry no items from the server: the web reads their cards itself. */
export function fillsItself(sectionType: string): boolean {
  return sectionType === TV_ON_NOW_TYPE;
}

/** A row of collections: its cards are collections, not titles. */
export const COLLECTION_POSTERS_TYPE = "collection_posters";

/** Whether rows of this type show collections rather than titles. */
export function holdsCollections(sectionType: string): boolean {
  return sectionType === COLLECTION_POSTERS_TYPE;
}

/**
 * Whether a row of this type may be a page's hero banner, which shows one
 * title: not a row of collections, nor a row the web fills itself.
 */
export function canBeHero(sectionType: string): boolean {
  return !holdsCollections(sectionType) && !fillsItself(sectionType);
}
