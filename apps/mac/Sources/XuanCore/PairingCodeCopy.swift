import Foundation

package enum PairingCodeCopy {
    case copied, failed, unavailable

    package var message: String {
        switch self {
        case .copied: return NSLocalizedString("配对码已复制", comment: "Pairing code copied")
        case .failed: return NSLocalizedString("复制失败，请重试", comment: "Clipboard write failed")
        case .unavailable: return NSLocalizedString("配对码已失效", comment: "Pairing code unavailable")
        }
    }
}

extension Invitation {
    // A click can arrive between expiry or replacement and the next UI refresh.
    package func copyCode(ifCurrent current: Invitation?, now: Date = Date(),
                          write: (String) -> Bool) -> PairingCodeCopy {
        guard expiresAt > now, current?.expiresAt == expiresAt, current?.code == code else {
            return .unavailable
        }
        return write(code) ? .copied : .failed
    }
}
