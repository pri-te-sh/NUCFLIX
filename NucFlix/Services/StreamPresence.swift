import Foundation

/// Whether this iPhone's player is streaming from the IPTV line right now.
///
/// Devices stream independently: TVs, other phones and this one can all play at once, up to what the provider
/// allows. The one clash NucFlix handles is on the same phone: a download running next to the player takes a
/// second connection and the phone's bandwidth, so the stream buffers or gets refused. `DownloadManager`
/// pauses downloads while this phone streams and picks them up again when playback stops.
///
/// Older versions shared "now playing" through users/{uid}/devices so phones paused for any device in the
/// household; that is gone (the documents are no longer written or read).
@MainActor
final class StreamPresence {
    static let shared = StreamPresence()

    private var streamingHere: PlaybackItem?

    private init() {}

    /// The player started (item) or stopped (nil) streaming from the line. Playing a downloaded file doesn't
    /// count. Returns true when a running download had to stop for it.
    @discardableResult
    func setStreaming(_ item: PlaybackItem?) -> Bool {
        streamingHere = item
        return DownloadManager.shared.setStreamingHere(item != nil)
    }
}
