import Foundation
import Vision

let url = URL(fileURLWithPath: CommandLine.arguments[1])
let request = VNRecognizeTextRequest()
request.recognitionLevel = .accurate
request.recognitionLanguages = ["zh-Hans", "en-US"]
request.usesLanguageCorrection = false
try VNImageRequestHandler(url: url).perform([request])
let rows = (request.results ?? [])
    .sorted { $0.boundingBox.midY > $1.boundingBox.midY }
    .compactMap { $0.topCandidates(1).first?.string }
let encoded = try JSONEncoder().encode(rows)
FileHandle.standardOutput.write(encoded)
