import Foundation
import PersonaWire

extension UIPlacementReader {
    /// The public layout step for a `hello`, and for the `features_changed` that replaces its features and owner on the
    /// same connection. Returns what the event said; nil for any other event.
    @discardableResult
    public func follow(_ event: HubEvent, client: HubClient) -> UIPlacementHello? {
        guard event.type == "hello" || event.type == UIPlacementHello.featuresChangedType,
              let hello = try? JSON.decoder.decode(UIPlacementHello.self, from: event.json) else { return nil }
        self.hello(hello, reconnected: event.type == "hello",
                   write: { try await client.placements($0, hello: hello) },
                   readPlan: { try await client.placementPlan(scope: $0, source: $1, hello: hello) }) {
            try await client.placements(hello: hello)
        }
        return hello
    }
}
