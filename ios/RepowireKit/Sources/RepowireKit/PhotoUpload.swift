import Foundation
import ImageIO
import UniformTypeIdentifiers

/// A photo as it leaves the phone: at most 2048 pixels on its long edge, upright,
/// re-encoded as JPEG with nothing but its pixels, so its EXIF (location
/// included) stays behind. What an agent needs to see, a fraction of a camera
/// original: a screenshot comes to a few hundred KB.
///
/// Pixels, not points (#896): the composer once drew "2048 points" at the
/// screen's 3x scale, so a 2796-pixel screenshot left as 6144 pixels and 1.7 MB,
/// too slow for a weak uplink.
public enum PhotoUpload {
    public static let longEdge = 2048
    public static let quality = 0.8

    /// The photo re-encoded, and its image for a preview; nil when `data` is not an image.
    public static func jpeg(_ data: Data) -> (data: Data, image: CGImage)? {
        guard let source = CGImageSourceCreateWithData(data as CFData, nil) else { return nil }
        let options: [CFString: Any] = [
            // From the full image, never an embedded thumbnail, and never larger than it.
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            // The EXIF orientation applied to the pixels, so it reads upright without the tag.
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: longEdge,
            kCGImageSourceShouldCacheImmediately: true,
        ]
        guard let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) else { return nil }
        let out = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil) else { return nil }
        // Only the quality: no source properties, so no EXIF, GPS or maker notes.
        CGImageDestinationAddImage(destination, image, [kCGImageDestinationLossyCompressionQuality: quality] as CFDictionary)
        guard CGImageDestinationFinalize(destination) else { return nil }
        return (out as Data, image)
    }
}
