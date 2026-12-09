import CoreGraphics
import Foundation
import ImageIO
import Testing
import UniformTypeIdentifiers

@testable import RepowireKit

struct PhotoUploadTests {
    /// A JPEG of `width` x `height` pixels, with a location and an EXIF orientation.
    private func photo(width: Int, height: Int, orientation: Int = 1) throws -> Data {
        let space = CGColorSpaceCreateDeviceRGB()
        let context = try #require(
            CGContext(
                data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0, space: space,
                bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue))
        context.setFillColor(CGColor(red: 0.2, green: 0.4, blue: 0.6, alpha: 1))
        context.fill(CGRect(x: 0, y: 0, width: width, height: height / 2))
        let image = try #require(context.makeImage())
        let out = NSMutableData()
        let destination = try #require(CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil))
        let properties: [CFString: Any] = [
            kCGImagePropertyOrientation: orientation,
            kCGImagePropertyGPSDictionary: [
                kCGImagePropertyGPSLatitude: 51.5, kCGImagePropertyGPSLatitudeRef: "N",
                kCGImagePropertyGPSLongitude: 0.12, kCGImagePropertyGPSLongitudeRef: "W",
            ],
            kCGImagePropertyExifDictionary: [kCGImagePropertyExifUserComment: "taken at home"],
        ]
        CGImageDestinationAddImage(destination, image, properties as CFDictionary)
        #expect(CGImageDestinationFinalize(destination))
        return out as Data
    }

    private func properties(_ data: Data) throws -> [CFString: Any] {
        let source = try #require(CGImageSourceCreateWithData(data as CFData, nil))
        return try #require(CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any])
    }

    @Test func `the fixture carries a location, so its absence later means something`() throws {
        #expect(try properties(photo(width: 40, height: 20))[kCGImagePropertyGPSDictionary] != nil)
    }

    /// #896: an iPhone screenshot (1290 x 2796) left as 2835 x 6144 pixels.
    @Test func `a screenshot comes down to 2048 pixels on its long edge, never up`() throws {
        let (data, image) = try #require(PhotoUpload.jpeg(photo(width: 1290, height: 2796)))
        #expect(image.height == 2048 && image.width == 945)
        let props = try properties(data)
        #expect(props[kCGImagePropertyPixelHeight] as? Int == 2048)
    }

    @Test func `a camera original comes down, and a small photo keeps its size`() throws {
        let camera = try #require(PhotoUpload.jpeg(photo(width: 4032, height: 3024)))
        #expect(camera.image.width == 2048 && camera.image.height == 1536)
        let small = try #require(PhotoUpload.jpeg(photo(width: 800, height: 600)))
        #expect(small.image.width == 800 && small.image.height == 600)
    }

    /// Orientation 6 is a portrait taken with the phone turned: stored landscape,
    /// shown rotated. It leaves upright, with no tag to rotate it again.
    @Test func `the orientation is applied to the pixels`() throws {
        let (data, image) = try #require(PhotoUpload.jpeg(photo(width: 4032, height: 3024, orientation: 6)))
        #expect(image.width == 1536 && image.height == 2048)
        #expect((try properties(data)[kCGImagePropertyOrientation] as? Int ?? 1) == 1)
    }

    @Test func `location and EXIF stay behind`() throws {
        let (data, _) = try #require(PhotoUpload.jpeg(photo(width: 4032, height: 3024)))
        let props = try properties(data)
        #expect(props[kCGImagePropertyGPSDictionary] == nil)
        let exif = props[kCGImagePropertyExifDictionary] as? [CFString: Any]
        #expect(exif?[kCGImagePropertyExifUserComment] == nil)
    }

    @Test func `not an image is nil`() {
        #expect(PhotoUpload.jpeg(Data("hello".utf8)) == nil)
    }

    @Test func `an upload waits longer the larger it is, up to five minutes`() {
        #expect(RelayAPI.uploadTimeout(bytes: 0) == 60)
        #expect(RelayAPI.uploadTimeout(bytes: 1_668_177) > 60 + 200)
        #expect(RelayAPI.uploadTimeout(bytes: 10 << 20) == 300)
    }
}
