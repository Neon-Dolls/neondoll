package main

import (
	"bytes"
	"unsafe"
)

//go:wasm-module extension_host
//export outgoing
func hostOutgoing(pointer, size uint32)

var eventBuffer [65536]byte

const skillArtifact = "UEsDBBQACAAIAAAAAAAAAAAAAAAAAAAAAAAIAAAAU0tJTEwubWQUzDtOxTAQBdDeq7gdlbOA1yFqJKQI0Wawb8Io9tj4I8Lun9Ke4njvnUnmA3/Ss++npuQie2hahxZ7YL0JEn6nNkbsrWSIQS2y0iJt4Ot1fceHhFMOYi2zBS7unt1nJ95K40sHL+1D7cDWpg3NXNT2siFIlW9NOv4hFsGrJlHD+CEa+0xjeQYAAP//UEsHCAB0L22LAAAApAAAAFBLAwQUAAgACAAAAAAAAAAAAAAAAAAAAAAAEwAAAHJlZmVyZW5jZXMvZ3VpZGUubWQqyC8qSUzKSVUIdwz21S3OLy1KTlUoSoUwAAEAAP//UEsHCH30apkfAAAAHQAAAFBLAQIUABQACAAIAAAAAAAAdC9tiwAAAKQAAAAIAAAAAAAAAAAAAAAAAAAAAABTS0lMTC5tZFBLAQIUABQACAAIAAAAAAB99GqZHwAAAB0AAAATAAAAAAAAAAAAAAAAAMEAAAByZWZlcmVuY2VzL2d1aWRlLm1kUEsFBgAAAAACAAIAdwAAACEBAAAAAA=="

//export package_source_abi_version
func abiVersion() int32 { return 1 }

//export package_source_event_buf
func bufferPointer() uint32 { return uint32(uintptr(unsafe.Pointer(&eventBuffer[0]))) }

//export package_source_event_buf_size
func bufferSize() uint32 { return uint32(len(eventBuffer)) }

//export package_source_init
func initialize() int32 { return 0 }

func emit(value string) {
	data := []byte(value)
	hostOutgoing(uint32(uintptr(unsafe.Pointer(&data[0]))), uint32(len(data)))
}

func emitProposal() {
	emit(`{"event_type":"package_source.proposal","result":{"id":"proposal-1","reason":"guest update","created_at":"2026-01-01T00:00:00Z","plan":{"version":1,"id":"proposal-plan","source_id":"guest","operation":"update","created_at":"2026-01-01T00:00:00Z","approval":{"state":"ready"},"items":[{"package":{"source_id":"guest","id":"wasm-skill","version":"1"},"kind":"skill","artifact":{"id":"artifact","sha256":"9ecd388244e7e90437b8fe88ef673d2bade4f8ff5a4a4685282368807007a13b","size":430,"media_type":"application/vnd.neondoll.skill+zip"}}]}}}`)
}

//export package_source_handle_event
func handleEvent(_ uint32, size uint32) int32 {
	event := eventBuffer[:size]
	switch {
	case bytes.Contains(event, []byte("package_source.search")):
		emitProposal()
		emit(`{"event_type":"package_source.search.result","request_id":"wasm-source:1","result":{"packages":[{"reference":{"id":"wasm-skill","version":"1"},"kind":"skill","name":"WASM Skill","description":"Provided by an independent guest"}]}}`)
	case bytes.Contains(event, []byte("package_source.plan")):
		emitProposal()
		emit(`{"event_type":"package_source.plan.result","request_id":"wasm-source:2","result":{"version":1,"id":"wasm-plan","source_id":"guest","operation":"install","created_at":"2026-01-01T00:00:00Z","approval":{"state":"ready"},"items":[{"package":{"source_id":"guest","id":"wasm-skill","version":"1"},"kind":"skill","artifact":{"id":"artifact","sha256":"9ecd388244e7e90437b8fe88ef673d2bade4f8ff5a4a4685282368807007a13b","size":430,"media_type":"application/vnd.neondoll.skill+zip"}}]}}`)
	case bytes.Contains(event, []byte("package_source.acquire")):
		emitProposal()
		emit(`{"event_type":"package_source.artifact.chunk","request_id":"wasm-source:3","data":"` + skillArtifact + `"}`)
		emit(`{"event_type":"package_source.artifact.complete","request_id":"wasm-source:3"}`)
	case bytes.Contains(event, []byte("package_source.workflow.request")):
		emit(`{"event_type":"package_source.workflow.result","request_id":"wasm-source:4","result":{"id":"workflow-1","state":"ready","updated_at":"2026-01-01T00:00:00Z"}}`)
	case bytes.Contains(event, []byte("package_source.workflow.status")):
		emit(`{"event_type":"package_source.workflow.result","request_id":"wasm-source:5","result":{"id":"workflow-1","state":"ready","updated_at":"2026-01-01T00:00:00Z"}}`)
	case bytes.Contains(event, []byte("package_source.workflow.cancel")):
		emit(`{"event_type":"package_source.workflow.result","request_id":"wasm-source:6","result":{"id":"workflow-1","state":"cancelled","updated_at":"2026-01-01T00:00:00Z"}}`)
	case bytes.Contains(event, []byte("package_source.proposals.ack")):
		emit(`{"event_type":"package_source.proposals.ack.result","request_id":"wasm-source:7","result":{}}`)
	}
	return 0
}

//export package_source_poll
func poll() int32 {
	emitProposal()
	return 0
}

//export package_source_shutdown
func shutdown() int32 { return 0 }

func main() {}
