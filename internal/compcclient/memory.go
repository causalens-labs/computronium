package compcclient

import (
	"context"
	"net/http"
	"strconv"
)

// GetMemory returns worker's memory bank: its stores by slug, each with its entries by number.
func (c *Client) GetMemory(ctx context.Context, tenant, worker string) (Memory, error) {
	return call[Memory](ctx, c, http.MethodGet, memoryPath(tenant, worker), nil)
}

// CreateMemoryStore creates a store in worker's memory bank.
func (c *Client) CreateMemoryStore(ctx context.Context, tenant, worker string, body CreateMemoryStoreInBody) (MemoryStore, error) {
	return call[MemoryStore](ctx, c, http.MethodPost, memoryPath(tenant, worker, "stores"), body)
}

// UpdateMemoryStore changes a store's guidance or limits.
func (c *Client) UpdateMemoryStore(ctx context.Context, tenant, worker, store string, body UpdateMemoryStoreInBody) (MemoryStore, error) {
	return call[MemoryStore](ctx, c, http.MethodPatch, memoryPath(tenant, worker, "stores", store), body)
}

// DeleteMemoryStore deletes a store and its entries.
func (c *Client) DeleteMemoryStore(ctx context.Context, tenant, worker, store string) error {
	return c.do(ctx, http.MethodDelete, memoryPath(tenant, worker, "stores", store), nil, nil)
}

// CreateMemoryEntry adds an entry to a store.
func (c *Client) CreateMemoryEntry(ctx context.Context, tenant, worker, store string, body CreateMemoryEntryInBody) (MemoryEntryWritten, error) {
	return call[MemoryEntryWritten](ctx, c, http.MethodPost, memoryPath(tenant, worker, "stores", store, "entries"), body)
}

// UpdateMemoryEntry changes an entry's text or pin.
func (c *Client) UpdateMemoryEntry(ctx context.Context, tenant, worker, store string, number int32, body UpdateMemoryEntryInBody) (MemoryEntryWritten, error) {
	return call[MemoryEntryWritten](ctx, c, http.MethodPatch, memoryPath(tenant, worker, "stores", store, "entries", strconv.Itoa(int(number))), body)
}

// DeleteMemoryEntry deletes an entry.
func (c *Client) DeleteMemoryEntry(ctx context.Context, tenant, worker, store string, number int32) error {
	return c.do(ctx, http.MethodDelete, memoryPath(tenant, worker, "stores", store, "entries", strconv.Itoa(int(number))), nil, nil)
}

// memoryPath is worker's memory path, then more segments.
func memoryPath(tenant, worker string, more ...string) string {
	return apiPath(append([]string{"tenants", tenant, "workers", worker, "memory"}, more...)...)
}
