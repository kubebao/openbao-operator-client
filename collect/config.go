package collect

import (
	"context"

	"github.com/kubebao/openbao-operator-client/adapter"
	"github.com/kubebao/openbao-operator-client/evidence"
)

// ConfigPolicy reads one named OpenBaoPolicy. It never follows a reference.
func (c *Client) ConfigPolicy(ctx context.Context, request Request) (Result[evidence.ConfigPolicy], error) {
	return resources(ctx, c, request, projection[evidence.ConfigPolicy]{
		kind:      "OpenBaoPolicy",
		resource:  "openbaopolicies",
		one:       adapter.ProjectConfigPolicy,
		reference: func(value evidence.ConfigPolicy) evidence.Reference { return value.Reference },
	})
}

// ConfigConnection reads one named, namespaced OpenBaoConnection.
func (c *Client) ConfigConnection(ctx context.Context, request Request) (Result[evidence.ConfigConnection], error) {
	return resources(ctx, c, request, projection[evidence.ConfigConnection]{
		kind:      "OpenBaoConnection",
		resource:  "openbaoconnections",
		one:       adapter.ProjectConfigConnection,
		reference: func(value evidence.ConfigConnection) evidence.Reference { return value.Reference },
	})
}

// ConfigPolicies collects a bounded OpenBaoPolicy LIST. It never follows connection references.
func (c *Client) ConfigPolicies(ctx context.Context, request Request) (Result[evidence.ConfigPolicy], error) {
	return resources(ctx, c, request, projection[evidence.ConfigPolicy]{
		kind:      "OpenBaoPolicy",
		resource:  "openbaopolicies",
		list:      adapter.ProjectConfigPolicyList,
		reference: func(value evidence.ConfigPolicy) evidence.Reference { return value.Reference },
	})
}

// ConfigConnections collects a bounded LIST of namespaced OpenBaoConnections.
func (c *Client) ConfigConnections(ctx context.Context, request Request) (Result[evidence.ConfigConnection], error) {
	return resources(ctx, c, request, projection[evidence.ConfigConnection]{
		kind:      "OpenBaoConnection",
		resource:  "openbaoconnections",
		list:      adapter.ProjectConfigConnectionList,
		reference: func(value evidence.ConfigConnection) evidence.Reference { return value.Reference },
	})
}
