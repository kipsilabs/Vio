package collectionutil

// MDBListMaxEntries bounds how many entries one sync reads from a list that has
// no item limit. Each entry becomes an external-ID lookup.
const MDBListMaxEntries = 10000
