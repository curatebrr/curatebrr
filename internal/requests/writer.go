// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"net/http"
	"net/url"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type arrClient struct {
	*Service
	connection store.Connection
	key        string
}

func (s *Service) readArr(ctx context.Context, c store.Connection, key, endpoint string, query url.Values, target any) error {
	client := arrClient{s, c, key}
	return client.send(ctx, arr.Request{Method: http.MethodGet, Endpoint: endpoint, Query: query}, target)
}

func (client arrClient) send(ctx context.Context, request arr.Request, target any) error {
	transport := store.Guard(client.db, client.transport, func(rt store.Runtime) bool {
		return rt.Allows(groups.Requests, client.connection.ID) && currentRequest(ctx, rt)
	})
	return sendArr(ctx, transport, client.connection, client.key, request, target)
}

type arrWrite struct {
	method, endpoint string
	query            url.Values
	body, target     any
	effects          []string
	addSeasons       []int
}

type arrWriter interface {
	write(context.Context, arrClient, arrWrite) error
}

type requestOperation struct {
	arrClient
	writer arrWriter
}

func (s *Service) direct(c store.Connection, key string) requestOperation {
	return requestOperation{arrClient{s, c, key}, directWriter{}}
}

func (op requestOperation) write(ctx context.Context, change arrWrite) error {
	return op.writer.write(ctx, op.arrClient, change)
}

type directWriter struct{}

func (directWriter) write(ctx context.Context, client arrClient, change arrWrite) error {
	return client.send(ctx, change.request(), change.target)
}

func (change arrWrite) request() arr.Request {
	return arr.Request{Method: change.method, Endpoint: change.endpoint, Query: change.query, Body: change.body}
}
