package collectionutil

// MDBListMaxEntries bounds how many entries one sync reads from a list that has
// no item limit. Each entry becomes an external-ID lookup.
//
// Upstream defines this next to its MDBList paging helpers; the fork keeps its
// own paging client, so the bound lives here for the callers that page through
// it (watch-sync profile lists, personal collections).
const MDBListMaxEntries = 10000
