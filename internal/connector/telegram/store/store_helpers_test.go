package store_test

import (
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/updates"
)

func updatesState(pts, qts, date, seq int) updates.State {
	return updates.State{Pts: pts, Qts: qts, Date: date, Seq: seq}
}

func peersKey(prefix string, id int64) peers.Key {
	return peers.Key{Prefix: prefix, ID: id}
}

func peersValue(accessHash int64) peers.Value {
	return peers.Value{AccessHash: accessHash}
}
