#include "net.h"
#include "turbojpeg.h"

#include <chrono>
#include <cstdint>
#include <cstring>
#include <cstdio>
#include <string>
#include <vector>

static bool read_exact(void* dst, size_t size) {
    return std::fread(dst, 1, size, stdin) == size;
}

static bool write_exact(const void* src, size_t size) {
    return std::fwrite(src, 1, size, stdout) == size && std::fflush(stdout) == 0;
}

static uint32_t elapsed_us(std::chrono::steady_clock::time_point start,
                           std::chrono::steady_clock::time_point end) {
    return static_cast<uint32_t>(
        std::chrono::duration_cast<std::chrono::microseconds>(end - start).count());
}

static void put_u32(unsigned char* dst, uint32_t value) {
    for (int i = 0; i < 4; i++) dst[i] = static_cast<unsigned char>(value >> (i * 8));
}

int main(int argc, char** argv) {
    if (argc != 2) return 2;
    ncnn::Net net;
    net.opt.num_threads = 1;
    net.opt.use_vulkan_compute = false;
    net.opt.use_fp16_storage = false;
    net.opt.use_fp16_arithmetic = false;
    const std::string base(argv[1]);
    if (net.load_param((base + ".param").c_str()) != 0 ||
        net.load_model((base + ".bin").c_str()) != 0) return 3;
    const char ready = 'T';  // Timed response: logit, decode, preprocess, network (microseconds).
    if (!write_exact(&ready, 1)) return 4;
    constexpr uint32_t max_jpeg = 1024 * 1024;
    constexpr uint32_t nv12_size = 640 * 360 * 3 / 2;
    constexpr uint32_t nv12_flag = 1u << 31;
    std::vector<unsigned char> frame;
    tjhandle decoder = tj3Init(TJINIT_DECOMPRESS);
    if (!decoder) return 12;
    constexpr int width = 640;
    constexpr int height = 360;
    // Both decoders overwrite the complete fixed-size image on every frame.
    std::vector<unsigned char> rgb(size_t(width) * height * 3);
    for (;;) {
        unsigned char length[4];
        if (!read_exact(length, sizeof(length))) return std::feof(stdin) ? 0 : 5;
        uint32_t coded_size = uint32_t(length[0]) | uint32_t(length[1]) << 8 |
                        uint32_t(length[2]) << 16 | uint32_t(length[3]) << 24;
        bool nv12 = (coded_size & nv12_flag) != 0;
        uint32_t size = coded_size & ~nv12_flag;
        if ((nv12 && size != nv12_size) || (!nv12 && (!size || size > max_jpeg))) return 6;
        frame.resize(size);
        if (!read_exact(frame.data(), size)) return 7;
        const auto decode_start = std::chrono::steady_clock::now();
        if (nv12) {
            ncnn::yuv420sp2rgb_nv12(frame.data(), width, height, rgb.data());
        } else {
            if (tj3DecompressHeader(decoder, frame.data(), size) != 0 ||
                tj3Get(decoder, TJPARAM_JPEGWIDTH) != width ||
                tj3Get(decoder, TJPARAM_JPEGHEIGHT) != height ||
                tj3Decompress8(decoder, frame.data(), size, rgb.data(), 0, TJPF_RGB) != 0) return 8;
        }
        const auto decode_end = std::chrono::steady_clock::now();
        ncnn::Mat input = ncnn::Mat::from_pixels(rgb.data(), ncnn::Mat::PIXEL_RGB, width, height);
        const float mean[3] = {123.675f, 116.28f, 103.53f};
        const float norm[3] = {1.0f / 58.395f, 1.0f / 57.12f, 1.0f / 57.375f};
        input.substract_mean_normalize(mean, norm);
        const auto preprocess_end = std::chrono::steady_clock::now();
        ncnn::Extractor extractor = net.create_extractor();
        if (extractor.input("in0", input) != 0) return 9;
        ncnn::Mat output;
        int extract_status = extractor.extract("out0", output);
        if (extract_status != 0 || output.dims != 1 || output.w != 1) {
            std::fprintf(stderr, "extract status=%d dims=%d width=%d total=%zu pack=%d\n", extract_status, output.dims, output.w, output.total(), output.elempack);
            return 10;
        }
        const auto network_end = std::chrono::steady_clock::now();
        float logit = ((const float*)output.data)[0];
        unsigned char response[16];
        static_assert(sizeof(logit) == 4, "float32 response required");
        uint32_t logit_bits;
        std::memcpy(&logit_bits, &logit, sizeof(logit_bits));
        put_u32(response, logit_bits);
        put_u32(response + 4, elapsed_us(decode_start, decode_end));
        put_u32(response + 8, elapsed_us(decode_end, preprocess_end));
        put_u32(response + 12, elapsed_us(preprocess_end, network_end));
        if (!write_exact(response, sizeof(response))) return 11;
    }
}
