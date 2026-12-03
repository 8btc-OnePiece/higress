package main

import (
	"net/http"
	"regexp"

	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/wasm-go/pkg/log"
	"github.com/higress-group/wasm-go/pkg/wrapper"
	"github.com/tidwall/gjson"
)

// Reserve before upstream execution. A slow receiver applies backpressure to new
// paid requests rather than evicting events that already represent consumption.
const maxPendingTeamReports = 1024

var validAdmissionReceipt = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString

// Configuration parsing runs synchronously in one Wasm VM. Streams keep the
// destination they reserved even when the root context reloads its rules.
var parsingDelivery *deliveryBuffer

type deliveryBuffer struct {
	tickRegistered bool
	pending        map[*teamEvent]struct{}
	destinations   map[deliveryDestination]*teamDelivery
	tick           uint64
}

type deliveryDestination struct {
	path    string
	receipt bool
	cluster wrapper.FQDNCluster
	timeout uint32
}

func prepareTeamDelivery(ctx wrapper.PluginContext) error {
	buffer, _ := ctx.GetContext("teamDeliveryBuffer").(*deliveryBuffer)
	if buffer == nil {
		buffer = &deliveryBuffer{pending: make(map[*teamEvent]struct{})}
		ctx.SetContext("teamDeliveryBuffer", buffer)
	}
	buffer.tickRegistered = false
	buffer.destinations = make(map[deliveryDestination]*teamDelivery)
	parsingDelivery = buffer
	return nil
}

func (b *deliveryBuffer) registerTick() {
	if !b.tickRegistered {
		wrapper.RegisterTickFunc(0, b.flush)
		b.tickRegistered = true
	}
}

func (b *deliveryBuffer) destination(cluster *wrapper.FQDNCluster, timeout uint32, path string, receipt bool) *teamDelivery {
	key := deliveryDestination{cluster: *cluster, timeout: timeout, path: path, receipt: receipt}
	if existing := b.destinations[key]; existing != nil {
		return existing
	}
	q := &teamDelivery{cluster: cluster, timeout: timeout, path: path, receipt: receipt, buffer: b}
	b.destinations[key] = q
	return q
}

type teamDelivery struct {
	path    string
	receipt bool
	cluster *wrapper.FQDNCluster
	timeout uint32
	buffer  *deliveryBuffer
}

type teamEvent struct {
	destination *teamDelivery
	id          string
	body        []byte
	sending     bool
	next        uint64
	delay       uint64
}

func (q *teamDelivery) reserve(id string) *teamEvent {
	if len(q.buffer.pending) >= maxPendingTeamReports {
		return nil
	}
	e := &teamEvent{id: id, destination: q}
	q.buffer.pending[e] = struct{}{}
	return e
}

// Run callouts on the plugin context. The SDK discards callbacks owned by an
// HTTP stream once its client disconnects, including successful acknowledgements.
func (b *deliveryBuffer) flush() {
	b.tick++
	sent := 0
	for e := range b.pending {
		q := e.destination
		if len(e.body) == 0 || e.sending || b.tick < e.next {
			continue
		}
		e.sending = true
		_, err := proxywasm.DispatchHttpCall(q.cluster.ClusterName(), [][2]string{
			{":method", http.MethodPost}, {":authority", q.cluster.HostName()},
			{":path", q.path}, {"content-type", "application/json"},
		}, e.body, nil, q.timeout, func(_, size, _ int) {
			headers, _ := proxywasm.GetHttpCallResponseHeaders()
			for _, h := range headers {
				if h[0] == ":status" && h[1] == "200" {
					reply, err := proxywasm.GetHttpCallResponseBody(0, size)
					if err == nil && gjson.GetBytes(reply, "data.success").Type == gjson.True &&
						(gjson.GetBytes(reply, "data.requestId").String() == e.id || gjson.GetBytes(reply, "data.request_id").String() == e.id) {
						delete(b.pending, e)
						return
					}
				}
			}
			e.retry(b.tick)
		})
		if err != nil {
			e.retry(b.tick)
		}
		sent++
		if sent == 32 {
			return
		}
	}
}

func (e *teamEvent) retry(tick uint64) {
	e.sending = false
	if e.delay == 0 {
		e.delay = 10 // SDK host ticks are 100 ms.
	} else {
		e.delay = min(2*e.delay, 600)
	}
	e.next = tick + e.delay
	log.Warnf("team report awaiting acknowledgement, requestId=%s, retryInTicks=%d", e.id, e.delay)
}
