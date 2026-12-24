package apiv2

import (
	"context"
	"net/http"

	"github.com/Silo-Server/silo-server/internal/api/handlers"
	"github.com/Silo-Server/silo-server/internal/mdblist"
)

// The personal collection side of the profile's own MDBList lists: the
// mdblist_account_lists capabilities and listMyMDBListLists. The lists are
// read with the acting profile's MDBList watch provider connection.

type profileMDBListAccountLists interface {
	ProfileMDBListAccountListsState(ctx context.Context, userID int, profileID string) (available, connectable bool)
	ProfileMDBListAccountLists(ctx context.Context, userID int, profileID string) (handlers.MDBListAccountListsView, error)
}

// profileMDBListAccountListsState reports mdblist_account_lists and
// mdblist_account_lists_connectable for the acting profile.
func (reg *Registry) profileMDBListAccountListsState(ctx context.Context) (available, connectable bool) {
	svc, ok := reg.deps.CollectionImports.(profileMDBListAccountLists)
	if !ok {
		return false, false
	}
	userID, p := actingUserID(ctx)
	if p != nil {
		return false, false
	}
	return svc.ProfileMDBListAccountListsState(ctx, userID, profileFrom(ctx))
}

func (reg *Registry) listMyMDBListLists(ctx context.Context, _ *struct{}) (*MDBListAccountListCollectionOutput, error) {
	userID, p := actingUserID(ctx)
	if p != nil {
		return nil, p
	}
	return reg.profileMDBListLists(ctx, userID, profileFrom(ctx))
}

// profileMDBListLists lists the lists of profile profileID's own MDBList
// account on account userID, read with that profile's MDBList connection.
func (reg *Registry) profileMDBListLists(ctx context.Context, userID int, profileID string) (*MDBListAccountListCollectionOutput, error) {
	svc, ok := reg.deps.CollectionImports.(profileMDBListAccountLists)
	if !ok {
		return mdblistAccountListsOf(handlers.MDBListAccountListsView{Lists: []mdblist.AccountList{}}), nil
	}
	view, err := svc.ProfileMDBListAccountLists(ctx, userID, profileID)
	if err != nil {
		return nil, collectionProblem(err)
	}
	return mdblistAccountListsOf(view), nil
}

// MDBListAccountList is one list of an MDBList account: either one the account
// owns, private ones included, or one it liked.
type MDBListAccountList struct {
	Name       string   `json:"name" example:"Weekend picks"`
	URL        string   `json:"url" format:"uri" doc:"The list page, which a synced collection stores" example:"https://mdblist.com/lists/example-user/weekend-picks"`
	MediaTypes []string `json:"media_types" enum:"movie,show" doc:"What the list holds; both for a list of movies and shows" example:"[\"movie\"]"`
	Items      int      `json:"items" example:"42"`
	Private    bool     `json:"private" doc:"Only the account can see the list; Silo reads it with the key" example:"true"`
	Dynamic    bool     `json:"dynamic" doc:"MDBList updates the list from its filters" example:"false"`
	Owned      bool     `json:"owned" doc:"false for a list the account liked" example:"true"`
}

// MDBListAccountListCollection is the envelope of an MDBList account's lists.
type MDBListAccountListCollection struct {
	Collection[MDBListAccountList]
	Configured bool `json:"configured" doc:"false when there is no MDBList API key to read with; items is then empty and clients hide the choice" example:"true"`
}

// MDBListAccountListCollectionOutput is an MDBList account lists response.
type MDBListAccountListCollectionOutput struct {
	Body MDBListAccountListCollection
}

func mdblistAccountListsOf(v handlers.MDBListAccountListsView) *MDBListAccountListCollectionOutput {
	items := make([]MDBListAccountList, 0, len(v.Lists))
	for _, l := range v.Lists {
		items = append(items, MDBListAccountList{
			Name: l.Name, URL: l.URL, MediaTypes: l.MediaTypes, Items: l.Items,
			Private: l.Private, Dynamic: l.Dynamic, Owned: l.Owned,
		})
	}
	return &MDBListAccountListCollectionOutput{Body: MDBListAccountListCollection{Collection: NewCollection(items), Configured: v.Configured}}
}

func registerMyMDBListLists(reg *Registry) {
	Register(reg, viewerOperation(humaOp(http.MethodGet, Prefix+"/collections/import/mdblist/mine", "listMyMDBListLists", "collections",
		"List the lists of the acting profile's own MDBList account, private ones included, read with its MDBList connection.")), reg.listMyMDBListLists)
}
