import SwiftUI
import AVFoundation

struct RootView: View {
    @Environment(AppState.self) var appState
    @Environment(CloudAccount.self) var cloud
    /// Netflix-style animated intro, shown once per cold launch
    @State private var showSplash = true
    @State private var pairResult: String?

    /// Changes whenever the session should (re)start: account, person profile, or the line's login.
    private var sessionKey: String {
        [cloud.uid ?? "", cloud.selectedProfileID ?? "", cloud.activeLine.map { "\($0.id)|\($0.hashValue)" } ?? ""]
            .joined(separator: "#")
    }

    var body: some View {
        ZStack {
            Group {
                switch screen {
                case .loading:
                    Color.black.ignoresSafeArea()
                case .signIn:
                    CloudAuthView()
                case .whoIsWatching:
                    ProfilePickerView()
                case .firstLine:
                    LineFormView(isFirstLine: true) { cloud.selectLine($0.id) }
                case .connecting:
                    ConnectingView()
                case .offline:
                    OfflineView()
                case .main:
                    MainTabView()
                }
            }
            .transition(.opacity)
            .animation(.easeInOut(duration: 0.35), value: screen)

            if showSplash {
                NucFlixSplashView {
                    withAnimation(.easeOut(duration: 0.45)) {
                        showSplash = false
                    }
                }
                .transition(.opacity)
                .zIndex(1)
            }
        }
        .preferredColorScheme(.dark)
        .task(id: sessionKey) {
            guard let uid = cloud.uid, let profile = cloud.selectedProfile, let line = cloud.activeLine else {
                if cloud.phase == .signedOut || cloud.selectedProfileID == nil, appState.activeProfileID != nil || appState.credentials != nil {
                    appState.signOut()
                }
                return
            }
            await appState.activate(line: line, profile: profile, uid: uid)
        }
        .onChange(of: cloud.selectedProfile) { _, profile in
            // Settings changed on another device (e.g. the TV) apply here right away.
            if let profile, appState.activeProfileID == profile.id { appState.applyProfilePrefs(profile) }
        }
        // A scanned TV QR code (nucflix://pair?code=...): one tap to confirm, so a stray QR can't add a TV silently.
        .alert("Pair this TV?", isPresented: Binding(
            get: { cloud.scannedPairCode != nil && cloud.phase == .signedIn && !showSplash },
            set: { if !$0 { cloud.scannedPairCode = nil } }
        )) {
            Button("Pair") {
                let code = cloud.scannedPairCode ?? ""
                cloud.scannedPairCode = nil
                Task {
                    if let name = await cloud.approvePairing(code: code) {
                        pairResult = "\(name) is paired. Pick a profile on the TV to start watching."
                    } else {
                        pairResult = cloud.authError ?? "Couldn't pair the TV."
                    }
                }
            }
            Button("Cancel", role: .cancel) { cloud.scannedPairCode = nil }
        } message: {
            Text("The TV showing code \(cloud.scannedPairCode ?? "") will get your profiles, IPTV lines, My List and Continue Watching.")
        }
        // Another phone's "sign in with another device" QR code (nucflix://signin?code=...): shows which device it
        // is before anything is approved.
        .sheet(isPresented: Binding(
            get: { cloud.scannedSignInCode != nil && cloud.phase == .signedIn && !showSplash },
            set: { if !$0 { cloud.scannedSignInCode = nil } }
        )) {
            ApproveDeviceView(initialCode: cloud.scannedSignInCode)
                .environment(cloud)
        }
        .alert("Pair a TV", isPresented: Binding(get: { pairResult != nil }, set: { if !$0 { pairResult = nil } })) {
            Button("OK", role: .cancel) { pairResult = nil }
        } message: {
            Text(pairResult ?? "")
        }
        .fullScreenCover(item: Bindable(appState).activePlayback) { item in
            IPTVPlayerView(item: item) {
                appState.activePlayback = nil
                appState.flushCloudProgress()
            }
            .environment(appState)
            .environment(cloud)
        }
    }

    private enum Screen: Equatable {
        case loading, signIn, whoIsWatching, firstLine, connecting, offline, main
    }

    private var screen: Screen {
        switch cloud.phase {
        case .starting: return .loading
        case .signedOut: return .signIn
        case .signedIn:
            guard cloud.profilesLoaded, cloud.linesLoaded else { return cloud.isOffline ? .offline : .loading }
            guard let profile = cloud.selectedProfile else { return .whoIsWatching }
            guard cloud.activeLine != nil else { return .firstLine }
            if appState.credentials != nil, appState.activeProfileID == profile.id { return .main }
            return .connecting
        }
    }
}

/// Shown while the chosen line logs in to the provider (or if it can't).
struct ConnectingView: View {
    @Environment(AppState.self) var appState
    @Environment(CloudAccount.self) var cloud
    @State private var showLines = false
    @State private var showDownloads = false

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()
            VStack(spacing: 18) {
                if let profile = cloud.selectedProfile {
                    ProfileAvatar(profile: profile, size: 84)
                }
                if let error = appState.authError, !appState.isAuthenticating {
                    Text("Couldn't connect to \(cloud.activeLine?.name ?? "your IPTV line")")
                        .font(.headline)
                        .foregroundStyle(.white)
                    Text(error)
                        .font(.footnote)
                        .foregroundStyle(.white.opacity(0.65))
                        .multilineTextAlignment(.center)
                    HStack(spacing: 12) {
                        Button("Try Again") {
                            guard let uid = cloud.uid, let profile = cloud.selectedProfile, let line = cloud.activeLine else { return }
                            Task { await appState.activate(line: line, profile: profile, uid: uid) }
                        }
                        .buttonStyle(.borderedProminent)
                        .tint(AppTheme.netflixRed)
                        Button("IPTV Lines") { showLines = true }
                            .buttonStyle(.bordered)
                            .tint(.white)
                    }
                    if !DownloadManager.shared.downloadedItems.isEmpty {
                        Button("Watch Downloads") { showDownloads = true }
                            .buttonStyle(.bordered)
                            .tint(.white)
                    }
                    Button("Switch Profile") { cloud.selectProfile(nil) }
                        .font(.footnote)
                        .foregroundStyle(.white.opacity(0.6))
                } else {
                    ProgressView().tint(.white)
                    Text("Connecting to \(cloud.activeLine?.name ?? "your IPTV line")…")
                        .font(.subheadline)
                        .foregroundStyle(.white.opacity(0.7))
                }
            }
            .padding(30)
        }
        .sheet(isPresented: $showLines) {
            LinesView().environment(cloud).environment(appState)
        }
        .sheet(isPresented: $showDownloads) {
            DownloadsView().environment(appState)
        }
    }
}

/// Shown when the app starts with no connection: profiles and lines live only in Firestore (never on disk), so
/// there's nothing to pick until it's back, but downloads play. Leaves by itself once the server answers.
struct OfflineView: View {
    @Environment(AppState.self) var appState
    @State private var showDownloads = false
    private var downloads = DownloadManager.shared

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()
            VStack(spacing: 18) {
                CouchflixWordmark(height: 30)
                    .padding(.bottom, 20)
                Image(systemName: "wifi.slash")
                    .font(.system(size: 44, weight: .light))
                    .foregroundStyle(.white.opacity(0.7))
                Text("You're offline")
                    .font(.title2.weight(.semibold))
                    .foregroundStyle(.white)
                if downloads.downloadedItems.isEmpty {
                    Text("Connect to the internet to watch Couchflix. Downloads you make play without a connection.")
                        .font(.subheadline)
                        .foregroundStyle(.white.opacity(0.65))
                        .multilineTextAlignment(.center)
                } else {
                    Text("Your downloads are ready to watch.")
                        .font(.subheadline)
                        .foregroundStyle(.white.opacity(0.65))
                    Button {
                        showDownloads = true
                    } label: {
                        Label("Go to Downloads", systemImage: "arrow.down.circle.fill")
                            .font(.headline)
                            .frame(maxWidth: 260)
                            .padding(.vertical, 6)
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(AppTheme.netflixRed)
                    .padding(.top, 8)
                }
            }
            .padding(30)
        }
        .sheet(isPresented: $showDownloads) {
            DownloadsView().environment(appState)
        }
    }
}

// MARK: - Animated Splash (the ribbon folds into the "C", the play triangle pops in, then a zoom through the colour)

struct NucFlixSplashView: View {
    let onFinish: () -> Void

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    // Ribbon build-up: top arm, middle sweep, bottom arm
    @State private var top: Double = 0
    @State private var middle: Double = 0
    @State private var bottom: Double = 0
    @State private var playScale: CGFloat = 0
    // Glow + zoom-through
    @State private var glow: Double = 0
    @State private var zoom: CGFloat = 1
    @State private var logoOpacity: Double = 1
    @State private var streaks: CGFloat = 0
    @State private var streakOpacity: Double = 0
    @State private var wordmarkOpacity: Double = 0
    // The yell: the C turns open like a jaw, the mouth shows and the uvula shakes
    @State private var yelling = false
    @State private var turn: Double = 0
    @State private var stretch: CGFloat = 0
    @State private var mouthOpen: Double = 0
    @State private var uvulaDrop: CGFloat = 0

    private let logoSize: CGFloat = 150

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            // Bands of colour bursting outward as the camera flies through the mark
            SpectrumStreaksView(progress: streaks)
                .opacity(streakOpacity)
                .blur(radius: 1.5 + (1 - streaks) * 6)
                .ignoresSafeArea()
                .allowsHitTesting(false)

            VStack(spacing: 26) {
                mark
                    .shadow(color: AppTheme.netflixRed.opacity(0.85 * glow), radius: 30 * glow)
                    .scaleEffect(zoom)
                    .opacity(logoOpacity)

                Text("Couchflix")
                    .font(.system(size: 30, weight: .heavy, design: .rounded))
                    .foregroundStyle(.white)
                    .opacity(wordmarkOpacity * logoOpacity)
            }
        }
        .task { await runSequence() }
        .accessibilityElement()
        .accessibilityLabel("Couchflix")
    }

    /// The ribbon "C" laid down piece by piece, with the play triangle inside. When it yells, the C turns so its
    /// opening points down like a dropped jaw, the mouth shows behind it and the uvula shakes.
    private var mark: some View {
        TimelineView(.animation(paused: !yelling)) { timeline in
            let t = timeline.date.timeIntervalSinceReferenceDate
            ZStack {
                CouchflixYellMouth(size: logoSize, uvulaDrop: uvulaDrop, time: yelling ? t : 0)
                    .opacity(mouthOpen)
                ZStack {
                    CouchflixRibbon(size: logoSize, top: top, middle: middle, bottom: bottom)
                    CouchflixPlay()
                        .fill(.white)
                        .scaleEffect(playScale)
                }
                .rotationEffect(.degrees(turn))
            }
            .frame(width: logoSize, height: logoSize)
            .scaleEffect(x: 1 - 0.05 * stretch, y: 1 + 0.09 * stretch)
            // A shout-shake while yelling
            .offset(x: yelling ? sin(t * 97) * 1.8 : 0, y: yelling ? cos(t * 83) * 1.3 : 0)
        }
    }

    @MainActor
    private func runSequence() async {
        if reduceMotion {
            top = 1; middle = 1; bottom = 1; playScale = 1
            withAnimation(.easeIn(duration: 0.3)) { wordmarkOpacity = 1 }
            try? await Task.sleep(nanoseconds: 900_000_000)
            onFinish()
            return
        }

        // 1. Lay the ribbon down: top arm, then the middle sweep folds over it, then the bottom arm (0.0 – 0.8s)
        withAnimation(.easeOut(duration: 0.25)) { top = 1 }
        try? await Task.sleep(nanoseconds: 200_000_000)
        withAnimation(.easeInOut(duration: 0.35)) { middle = 1 }
        try? await Task.sleep(nanoseconds: 300_000_000)
        withAnimation(.easeOut(duration: 0.25)) { bottom = 1 }
        try? await Task.sleep(nanoseconds: 220_000_000)
        withAnimation(.spring(response: 0.32, dampingFraction: 0.55)) { playScale = 1 }

        // 2. Glow and show the name
        try? await Task.sleep(nanoseconds: 220_000_000)
        withAnimation(.easeOut(duration: 0.25)) { glow = 1; wordmarkOpacity = 1 }
        try? await Task.sleep(nanoseconds: 450_000_000)

        // 3. Yell: the C swings open like a jaw, swallows the play button, and the uvula drops and shakes
        yelling = true
        withAnimation(.spring(response: 0.38, dampingFraction: 0.6)) { turn = 90; stretch = 1 }
        withAnimation(.easeIn(duration: 0.16)) { playScale = 0.001 }
        withAnimation(.easeOut(duration: 0.2)) { mouthOpen = 1 }
        try? await Task.sleep(nanoseconds: 120_000_000)
        withAnimation(.spring(response: 0.3, dampingFraction: 0.45)) { uvulaDrop = 1 }
        try? await Task.sleep(nanoseconds: 780_000_000)

        // 4. Zoom down the throat into the colour
        withAnimation(.easeIn(duration: 0.75)) {
            zoom = 14
            wordmarkOpacity = 0
        }
        withAnimation(.easeOut(duration: 0.35)) { streakOpacity = 1 }
        withAnimation(.easeOut(duration: 0.9)) { streaks = 1 }
        try? await Task.sleep(nanoseconds: 380_000_000)
        withAnimation(.easeIn(duration: 0.3)) { logoOpacity = 0 }
        try? await Task.sleep(nanoseconds: 420_000_000)
        withAnimation(.easeIn(duration: 0.3)) { streakOpacity = 0 }
        try? await Task.sleep(nanoseconds: 200_000_000)

        onFinish()
    }
}


/// The inside of the yelling C: a dark mouth with a tongue, and the uvula hanging from the centre of the soft
/// palate, vibrating. `time` drives the vibration (0 holds it still).
private struct CouchflixYellMouth: View {
    var size: CGFloat
    var uvulaDrop: CGFloat
    var time: Double

    var body: some View {
        let inner = size / 2 - CouchflixMark.lineWidth(size)
        let uvulaWidth = size * 0.13
        let uvulaHeight = size * 0.23
        // Tucked a little under the ribbon so it hangs from its inner edge
        let tuck = size * 0.03
        ZStack {
            // Mouth and tongue, clipped to the inside of the C
            ZStack {
                Circle()
                    .fill(RadialGradient(colors: [Color(red: 0.08, green: 0, blue: 0.01), Color(red: 0.30, green: 0.01, blue: 0.04)],
                                         center: .center, startRadius: 0, endRadius: inner))
                Ellipse()
                    .fill(LinearGradient(colors: [Color(red: 0.93, green: 0.36, blue: 0.43), Color(red: 0.70, green: 0.16, blue: 0.24)],
                                         startPoint: .top, endPoint: .bottom))
                    .frame(width: inner * 1.7, height: inner * 0.9)
                    .offset(y: inner * 0.72)
            }
            .frame(width: inner * 2 + 2, height: inner * 2 + 2)
            .clipShape(Circle())
            // Uvula: wobbles fast about where it hangs
            UvulaShape()
                .fill(LinearGradient(colors: [Color(red: 0.80, green: 0.20, blue: 0.28), Color(red: 1.0, green: 0.45, blue: 0.52)],
                                     startPoint: .top, endPoint: .bottom))
                .frame(width: uvulaWidth, height: uvulaHeight)
                .scaleEffect(x: 1, y: max(0.001, uvulaDrop) * (1 + 0.06 * sin(time * 2 * .pi * 9)), anchor: .top)
                .rotationEffect(.degrees(sin(time * 2 * .pi * 14) * 17 * Double(uvulaDrop)), anchor: .top)
                .offset(y: -inner - tuck + uvulaHeight / 2)
        }
        .frame(width: size, height: size)
    }
}

/// A teardrop that is narrow where it hangs and round at the bottom.
private struct UvulaShape: Shape {
    func path(in r: CGRect) -> Path {
        let w = r.width
        let bulb = CGPoint(x: r.midX, y: r.maxY - w / 2)
        var p = Path()
        p.move(to: CGPoint(x: r.midX - w * 0.24, y: r.minY))
        p.addCurve(to: CGPoint(x: r.minX, y: bulb.y),
                   control1: CGPoint(x: r.midX - w * 0.22, y: r.minY + r.height * 0.35),
                   control2: CGPoint(x: r.minX, y: bulb.y - r.height * 0.2))
        p.addArc(center: bulb, radius: w / 2, startAngle: .degrees(180), endAngle: .degrees(0), clockwise: true)
        p.addCurve(to: CGPoint(x: r.midX + w * 0.24, y: r.minY),
                   control1: CGPoint(x: r.maxX, y: bulb.y - r.height * 0.2),
                   control2: CGPoint(x: r.midX + w * 0.22, y: r.minY + r.height * 0.35))
        p.closeSubpath()
        return p
    }
}

/// Vertical bands of colour that burst outward from the centre as the camera "flies" through the mark
private struct SpectrumStreaksView: View {
    var progress: CGFloat

    private struct Band {
        let position: CGFloat   // 0...1 across the screen
        let width: CGFloat      // relative width
        let color: Color
    }

    private static let bands: [Band] = {
        let palette: [Color] = [
            Color(red: 0.90, green: 0.04, blue: 0.08), Color(red: 0.70, green: 0.03, blue: 0.06),
            Color(red: 1.00, green: 0.30, blue: 0.20), Color(red: 0.95, green: 0.10, blue: 0.45),
            Color(red: 0.55, green: 0.10, blue: 0.75), Color(red: 0.20, green: 0.35, blue: 0.95),
            Color(red: 0.10, green: 0.75, blue: 0.95), Color(red: 1.00, green: 0.75, blue: 0.10),
            Color(red: 0.98, green: 0.45, blue: 0.05), Color(red: 0.35, green: 0.85, blue: 0.40)
        ]
        var generator = SplitMix(seed: 0xC0FFEE)
        return (0..<56).map { i in
            Band(
                position: CGFloat(generator.nextUnit()),
                width: 0.004 + CGFloat(generator.nextUnit()) * 0.03,
                color: palette[(i * 7 + Int(generator.nextUnit() * 10)) % palette.count]
            )
        }
    }()

    var body: some View {
        Canvas { context, size in
            let cx = size.width / 2
            for band in Self.bands {
                // Bands start bunched at the centre and fan out to their final position
                let finalX = band.position * size.width
                let x = cx + (finalX - cx) * progress
                let w = max(1, band.width * size.width * (0.3 + progress))
                let rect = CGRect(x: x - w / 2, y: 0, width: w, height: size.height)
                context.fill(Path(rect), with: .linearGradient(
                    Gradient(colors: [band.color.opacity(0), band.color, band.color, band.color.opacity(0)]),
                    startPoint: CGPoint(x: x, y: 0),
                    endPoint: CGPoint(x: x, y: size.height)
                ))
            }
        }
    }

    private struct SplitMix {
        var state: UInt64
        init(seed: UInt64) { state = seed }
        mutating func nextUnit() -> Double {
            state &+= 0x9E3779B97F4A7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58476D1CE4E5B9
            z = (z ^ (z >> 27)) &* 0x94D049BB133111EB
            z ^= z >> 31
            return Double(z % 1_000_000) / 1_000_000
        }
    }
}
