namespace AHADesktop {
    using System.Drawing.Drawing2D;
    public static partial class Native {
        static readonly ImageCodecInfo JPEGCodec = FindJPEGCodec();
        static ImageCodecInfo FindJPEGCodec() {
            foreach (ImageCodecInfo codec in ImageCodecInfo.GetImageEncoders())
                if (codec.FormatID == ImageFormat.Jpeg.Guid) return codec;
            return null;
        }
        // Compare every captured byte before resize/JPEG. The worker keeps
        // neither the original bitmap nor a copy between requests.
        [DllImport("bcrypt.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
        static extern int BCryptOpenAlgorithmProvider(out IntPtr provider, string name, string implementation, uint flags);
        [DllImport("bcrypt.dll")]
        static extern int BCryptCloseAlgorithmProvider(IntPtr provider, uint flags);
        [DllImport("bcrypt.dll")]
        static extern int BCryptHash(IntPtr provider, IntPtr secret, int secretSize, IntPtr data, int size,
            [Out] byte[] output, int outputSize);
        static string PreviewHash(Bitmap bitmap) {
            IntPtr provider = IntPtr.Zero;
            try {
                if (BCryptOpenAlgorithmProvider(out provider, "SHA256", null, 0) != 0) return "";
                BitmapData pixels = bitmap.LockBits(new Rectangle(0, 0, bitmap.Width, bitmap.Height),
                    ImageLockMode.ReadOnly, bitmap.PixelFormat);
                try {
                    if (pixels.Stride != bitmap.Width * 4) return "";
                    byte[] digest = new byte[32];
                    if (BCryptHash(provider, IntPtr.Zero, 0, pixels.Scan0, pixels.Stride * bitmap.Height,
                        digest, digest.Length) == 0) return Convert.ToBase64String(digest);
                } finally { bitmap.UnlockBits(pixels); }
            } catch { return ""; }
            finally { if (provider != IntPtr.Zero) BCryptCloseAlgorithmProvider(provider, 0); }
            return "";
        }
        static void SavePreviewJPEG(Bitmap scaled, int quality, MemoryStream stream) {
            using (var parameters = new EncoderParameters(1)) {
                parameters.Param[0] = new EncoderParameter(System.Drawing.Imaging.Encoder.Quality, (long)quality);
                scaled.Save(stream, JPEGCodec, parameters);
            }
        }
        static string EncodePreview(Bitmap scaled, int quality, out string error) {
            error = "";
            using (var stream = new MemoryStream()) {
                SavePreviewJPEG(scaled, quality, stream);
                if (stream.Length > 6 * 1024 * 1024) { error = "capture_size_limit"; return ""; }
                return Convert.ToBase64String(stream.GetBuffer(), 0, (int)stream.Length);
            }
        }
        static InterpolationMode PreviewFilter(int width, int height, int previewWidth, int previewHeight, int quality) {
            // At most 1.5 source pixels per axis for each output pixel.
            // Keep the prefilter for larger reductions and text-quality tiers.
            return quality < 80 && previewWidth * 3 >= width * 2 && previewHeight * 3 >= height * 2
                ? InterpolationMode.Bilinear : InterpolationMode.HighQualityBilinear;
        }
        static void DrawPreview(Bitmap original, Bitmap scaled, InterpolationMode filter) {
            using (Graphics graphics = Graphics.FromImage(scaled)) {
                graphics.InterpolationMode = filter;
                graphics.PixelOffsetMode = PixelOffsetMode.HighQuality;
                graphics.DrawImage(original, new Rectangle(0, 0, scaled.Width, scaled.Height),
                    new Rectangle(0, 0, original.Width, original.Height), GraphicsUnit.Pixel);
            }
        }
        static string ScaleAndEncodePreview(Bitmap original, int previewWidth, int previewHeight, int quality, out string error) {
            int width = original.Width, height = original.Height;
            if (previewWidth == width && previewHeight == height)
                return EncodePreview(original, quality, out error);
            using (var scaled = new Bitmap(previewWidth, previewHeight, PixelFormat.Format24bppRgb)) {
                DrawPreview(original, scaled, PreviewFilter(width, height, previewWidth, previewHeight, quality));
                return EncodePreview(scaled, quality, out error);
            }
        }
        static string CapturePreview(Surface surface, int maxWidth, int maxHeight, int quality,
            bool track, string previous, out string pixelHash, out bool unchanged,
            out int previewWidth, out int previewHeight, out string error) {
            error = "";
            previewWidth = previewHeight = 0;
            pixelHash = ""; unchanged = false;
            long width = (long)surface.Bounds.Right - surface.Bounds.Left;
            long height = (long)surface.Bounds.Bottom - surface.Bounds.Top;
            if (!surface.Desktop && IsIconic(surface.Target.Handle)) { error = "window_minimized"; return ""; }
            if (width <= 0 || height <= 0 || width > 8192 || height > 8192 || width * height > MaxPixels) {
                error = "capture_size_limit"; return "";
            }
            double scale = Math.Min(1.0, Math.Min(maxWidth / (double)width, maxHeight / (double)height));
            previewWidth = Math.Max(1, (int)Math.Floor(width * scale));
            previewHeight = Math.Max(1, (int)Math.Floor(height * scale));
            bool physical = !surface.Desktop && ForegroundUnobscured(surface);
            try {
                using (var original = new Bitmap((int)width, (int)height, PixelFormat.Format32bppArgb)) {
                    using (Graphics graphics = Graphics.FromImage(original)) {
                        if (surface.Desktop || physical)
                            graphics.CopyFromScreen(surface.Bounds.Left, surface.Bounds.Top, 0, 0,
                                new Size((int)width, (int)height), CopyPixelOperation.SourceCopy);
                        else {
                            IntPtr dc = graphics.GetHdc();
                            try {
                                if (!PrintWindow(surface.Target.Handle, dc, 2)) { error = "window_capture_unavailable"; return ""; }
                            } finally { graphics.ReleaseHdc(dc); }
                        }
                    }
                    if (physical && !ForegroundUnobscured(surface)) { error = "window_capture_obscured"; return ""; }
                    if (!surface.Desktop && !physical) {
                        bool varied = false;
                        int first = original.GetPixel(0, 0).ToArgb();
                        for (int y = 0; y < height && !varied; y += Math.Max(1, (int)height / 32))
                            for (int x = 0; x < width && !varied; x += Math.Max(1, (int)width / 32))
                                varied = original.GetPixel(x, y).ToArgb() != first;
                        if (!varied) { error = "window_capture_blank"; return ""; }
                    }
                    if (track && surface.ControlError == "") {
                        pixelHash = PreviewHash(original);
                        if (pixelHash != "" && pixelHash == previous) { unchanged = true; return ""; }
                    }
                    return ScaleAndEncodePreview(original, previewWidth, previewHeight, quality, out error);
                }
            } catch { error = "window_capture_unavailable"; return ""; }
        }
        public static string RunPreview(string requestJSON) {
            try {
                if (SetThreadDpiAwarenessContext(new IntPtr(-4)) == IntPtr.Zero) Fail("native_unavailable");
                var request = JSON.Deserialize<Dictionary<string, object>>(requestJSON);
                var frame = request["frame"] as Dictionary<string, object>;
                if (frame == null) Fail("invalid_request");
                int maxWidth = (int)Number(frame, "max_width"), maxHeight = (int)Number(frame, "max_height"),
                    quality = (int)Number(frame, "quality");
                if (maxWidth < 320 || maxWidth > 1920 || maxHeight < 180 || maxHeight > 1080 || quality < 35 || quality > 85)
                    Fail("invalid_request");
                string id = Text(request, "window_id");
                Surface surface = ReadSurface(id, true);
                int previewWidth, previewHeight;
                string error, pixelHash;
                bool unchanged;
                string previous = Text(request, "surface") == surface.Identity ? Text(request, "previous_hash") : "";
                string image = CapturePreview(surface, maxWidth, maxHeight, quality, request.ContainsKey("track"),
                    previous, out pixelHash, out unchanged, out previewWidth, out previewHeight, out error);
                Surface after = ReadSurface(id, true);
                ReconcileCapture(surface, after, ref image, ref error);
                if (unchanged && (error != "" || surface.ControlError != "")) {
                    unchanged = false;
                    if (error == "") error = "refresh_required";
                }
                var observation = Obj("window", surface.Window, "elements", new object[0], "image", image,
                    "width", Math.Max(0L, (long)surface.Bounds.Right - surface.Bounds.Left),
                    "height", Math.Max(0L, (long)surface.Bounds.Bottom - surface.Bounds.Top),
                    "surface", surface.Identity, "capture_error", error, "mime", "image/jpeg",
                    "preview_width", previewWidth, "preview_height", previewHeight,
                    "control_error", surface.ControlError, "input_actions", CaptureActions(surface, image));
                return JSON.Serialize(Obj("ok", true, "observation", observation, "pixel_hash", pixelHash, "unchanged", unchanged));
            } catch (NativeFailure ex) { return JSON.Serialize(Obj("ok", false, "error", ex.Code)); }
            catch { return JSON.Serialize(Obj("ok", false, "error", "native_unavailable")); }
        }
    }
}
