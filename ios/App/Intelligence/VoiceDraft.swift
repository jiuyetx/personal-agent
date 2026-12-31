@preconcurrency import AVFoundation
@preconcurrency import Speech
import Observation

/// Dictation stays on the device and only fills a draft. The composer owns sending.
@Observable @MainActor
final class VoiceDraft {
    private(set) var recording = false
    private(set) var starting = false
    private(set) var transcript = ""
    private(set) var problem: String?
    @ObservationIgnored private let engine = AVAudioEngine()
    @ObservationIgnored private var audio: SFSpeechAudioBufferRecognitionRequest?
    @ObservationIgnored private var task: SFSpeechRecognitionTask?
    @ObservationIgnored private var expiry: Task<Void, Never>?
    @ObservationIgnored private var token = UUID()
    @ObservationIgnored private var hasTap = false
    @ObservationIgnored private var audioActive = false

    func start() async {
        guard !recording, !starting else { return }
        starting = true
        problem = nil
        transcript = ""
        let id = UUID()
        token = id
        defer { if token == id { starting = false } }
        guard let recognizer = SFSpeechRecognizer(), recognizer.supportsOnDeviceRecognition,
              recognizer.isAvailable else {
            problem = "当前设备或语言暂不支持本机语音识别。"
            return
        }
        let speech = await Self.speechAuthorization(using: SFSpeechRecognizer.requestAuthorization)
        guard token == id, !Task.isCancelled else { return }
        guard speech == .authorized, await AVAudioApplication.requestRecordPermission() else {
            if token == id { problem = "可在 iOS 设置中开启语音识别与麦克风权限。" }
            return
        }
        guard token == id, !Task.isCancelled else { return }

        do {
            let session = AVAudioSession.sharedInstance()
            try session.setCategory(.record, mode: .measurement)
            try session.setActive(true)
            audioActive = true
            let request = SFSpeechAudioBufferRecognitionRequest()
            request.requiresOnDeviceRecognition = true
            request.shouldReportPartialResults = true
            audio = request
            let input = engine.inputNode
            let format = input.outputFormat(forBus: 0)
            guard format.sampleRate > 0, format.channelCount > 0 else {
                stop()
                problem = "当前没有可用的麦克风。"
                return
            }
            input.installTap(onBus: 0, bufferSize: 1024, format: format, block: Self.microphoneTap(request))
            hasTap = true
            task = recognizer.recognitionTask(with: request, resultHandler: Self.recognitionHandler { [weak self] text, finished, failed in
                guard let self, self.token == id else { return }
                if let text { self.transcript = text }
                if failed && self.transcript.isEmpty { self.problem = "没有识别到语音，请再试一次。" }
                if finished || failed { self.stop() }
            })
            engine.prepare()
            try engine.start()
            recording = true
            expiry = Task {
                do { try await Task.sleep(for: .seconds(45)) } catch { return }
                if id == token { stop() }
            }
        } catch {
            stop()
            problem = "暂时无法启动语音输入。"
        }
    }

    func dismissProblem() {
        problem = nil
    }

    func stop() {
        token = UUID()
        starting = false
        recording = false
        expiry?.cancel()
        expiry = nil
        if engine.isRunning { engine.stop() }
        if hasTap { engine.inputNode.removeTap(onBus: 0); hasTap = false }
        audio?.endAudio()
        audio = nil
        task?.cancel()
        task = nil
        if audioActive {
            try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
            audioActive = false
        }
    }

    // Speech can reply on a background queue. Only the awaiting caller needs MainActor.
    static func speechAuthorization(
        using request: (@escaping @Sendable (SFSpeechRecognizerAuthorizationStatus) -> Void) -> Void
    ) async -> SFSpeechRecognizerAuthorizationStatus {
        await withCheckedContinuation { continuation in
            request { status in continuation.resume(returning: status) }
        }
    }

    private nonisolated static func microphoneTap(_ request: SFSpeechAudioBufferRecognitionRequest) -> AVAudioNodeTapBlock {
        { buffer, _ in request.append(buffer) }
    }

    private nonisolated static func recognitionHandler(
        _ receive: @escaping @MainActor @Sendable (String?, Bool, Bool) -> Void
    ) -> (SFSpeechRecognitionResult?, Error?) -> Void {
        { result, error in
            let text = result?.bestTranscription.formattedString
            let finished = result?.isFinal == true
            let failed = error != nil
            Task { @MainActor in receive(text, finished, failed) }
        }
    }
}
