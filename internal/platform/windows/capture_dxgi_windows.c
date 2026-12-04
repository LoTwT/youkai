//go:build windows && cgo

#define COBJMACROS
#include "capture_dxgi_windows.h"
#include <initguid.h>
#include <d3d11.h>
#include <dxgi1_2.h>
#include <stdlib.h>
#include <string.h>

struct youkaidxgi {
    ID3D11Device *device;
    ID3D11DeviceContext *context;
    IDXGIOutputDuplication *output;
    ID3D11Texture2D *readback;
    UINT width;
    UINT height;
};

void youi_dxgi_close(youkaidxgi *state) {
    if (!state) return;
    if (state->readback) ID3D11Texture2D_Release(state->readback);
    if (state->output) IDXGIOutputDuplication_Release(state->output);
    if (state->context) ID3D11DeviceContext_Release(state->context);
    if (state->device) ID3D11Device_Release(state->device);
    free(state);
}

static HRESULT duplicate_monitor(IDXGIAdapter1 *adapter, const RECT *monitor, youkaidxgi *state) {
    for (UINT i = 0; ; i++) {
        IDXGIOutput *output = NULL;
        HRESULT hr = IDXGIAdapter1_EnumOutputs(adapter, i, &output);
        if (hr == DXGI_ERROR_NOT_FOUND) return S_FALSE;
        if (FAILED(hr)) return hr;
        DXGI_OUTPUT_DESC desc;
        hr = IDXGIOutput_GetDesc(output, &desc);
        if (FAILED(hr) || !desc.AttachedToDesktop || !EqualRect(monitor, &desc.DesktopCoordinates)) {
            IDXGIOutput_Release(output);
            continue;
        }
        IDXGIOutput1 *output1 = NULL;
        if (desc.Rotation != DXGI_MODE_ROTATION_IDENTITY) {
            IDXGIOutput_Release(output);
            return DXGI_ERROR_UNSUPPORTED;
        }
        hr = IDXGIOutput_QueryInterface(output, &IID_IDXGIOutput1, (void **)&output1);
        IDXGIOutput_Release(output);
        if (FAILED(hr)) return hr;
        hr = D3D11CreateDevice((IDXGIAdapter *)adapter, D3D_DRIVER_TYPE_UNKNOWN, NULL,
            D3D11_CREATE_DEVICE_BGRA_SUPPORT, NULL, 0, D3D11_SDK_VERSION,
            &state->device, NULL, &state->context);
        if (SUCCEEDED(hr)) {
            hr = IDXGIOutput1_DuplicateOutput(output1, (IUnknown *)state->device, &state->output);
        }
        IDXGIOutput1_Release(output1);
        return hr;
    }
}

HRESULT youi_dxgi_open(youkaidxgi **out, LONG left, LONG top, LONG right, LONG bottom) {
    *out = NULL;
    youkaidxgi *state = calloc(1, sizeof(*state));
    if (!state) return E_OUTOFMEMORY;
    // GetDesc virtualizes desktop coordinates for DPI-unaware callers.
    // The collector supplies physical rectangles, so use that same space.
    typedef DPI_AWARENESS_CONTEXT (WINAPI *set_dpi_context)(DPI_AWARENESS_CONTEXT);
    FARPROC proc = GetProcAddress(GetModuleHandleW(L"user32.dll"), "SetThreadDpiAwarenessContext");
    set_dpi_context set_dpi = (set_dpi_context)(void (WINAPI *)(void))proc;
    DPI_AWARENESS_CONTEXT previous = set_dpi ? set_dpi(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2) : NULL;
    IDXGIFactory1 *factory = NULL;
    HRESULT hr = CreateDXGIFactory1(&IID_IDXGIFactory1, (void **)&factory);
    if (SUCCEEDED(hr)) {
        const RECT monitor = {left, top, right, bottom};
        for (UINT i = 0; ; i++) {
            IDXGIAdapter1 *adapter = NULL;
            hr = IDXGIFactory1_EnumAdapters1(factory, i, &adapter);
            if (FAILED(hr)) break;
            hr = duplicate_monitor(adapter, &monitor, state);
            IDXGIAdapter1_Release(adapter);
            if (hr != S_FALSE) break;
        }
        IDXGIFactory1_Release(factory);
    }
    if (previous) set_dpi(previous);
    if (FAILED(hr)) {
        youi_dxgi_close(state);
        return hr;
    }
    *out = state;
    return S_OK;
}

int64_t youi_dxgi_fence(int64_t elapsed_ns) {
    LARGE_INTEGER now, frequency;
    QueryPerformanceCounter(&now);
    QueryPerformanceFrequency(&frequency);
    return now.QuadPart - (int64_t)((double)elapsed_ns * (double)frequency.QuadPart / 1.0e9);
}

static HRESULT ensure_readback(youkaidxgi *state, UINT width, UINT height) {
    if (state->readback && state->width == width && state->height == height) return S_OK;
    if (state->readback) {
        ID3D11Texture2D_Release(state->readback);
        state->readback = NULL;
        state->width = 0;
        state->height = 0;
    }
    D3D11_TEXTURE2D_DESC desc = {0};
    desc.Width = width;
    desc.Height = height;
    desc.MipLevels = 1;
    desc.ArraySize = 1;
    desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
    desc.SampleDesc.Count = 1;
    desc.Usage = D3D11_USAGE_STAGING;
    desc.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
    HRESULT hr = ID3D11Device_CreateTexture2D(state->device, &desc, NULL, &state->readback);
    if (SUCCEEDED(hr)) {
        state->width = width;
        state->height = height;
    }
    return hr;
}

static HRESULT read_regions(youkaidxgi *state, IDXGIResource *resource, UINT x, UINT y,
    UINT width, UINT height, const youi_dxgi_tile *tiles, UINT count, uint8_t *rgba) {
    if (count > 0 && (!tiles || !rgba)) return E_INVALIDARG;
    for (UINT i = 0; i < count; i++) {
        const youi_dxgi_tile tile = tiles[i];
        if (tile.x > width || tile.y > height || tile.width > width - tile.x || tile.height > height - tile.y) {
            return E_INVALIDARG;
        }
    }
    ID3D11Texture2D *surface = NULL;
    HRESULT hr = IDXGIResource_QueryInterface(resource, &IID_ID3D11Texture2D, (void **)&surface);
    if (FAILED(hr)) return hr;
    D3D11_TEXTURE2D_DESC desktop;
    ID3D11Texture2D_GetDesc(surface, &desktop);
    if (desktop.Format != DXGI_FORMAT_B8G8R8A8_UNORM) {
        ID3D11Texture2D_Release(surface);
        return DXGI_ERROR_UNSUPPORTED;
    }
    if (x > desktop.Width || y > desktop.Height ||
        width > desktop.Width - x || height > desktop.Height - y) {
        ID3D11Texture2D_Release(surface);
        return E_INVALIDARG;
    }
    hr = ensure_readback(state, width, height);
    if (FAILED(hr)) {
        ID3D11Texture2D_Release(surface);
        return hr;
    }
    for (UINT i = 0; i < count; i++) {
        const youi_dxgi_tile tile = tiles[i];
        const UINT left = x + tile.x;
        const UINT top = y + tile.y;
        const D3D11_BOX box = {left, top, 0, left + tile.width, top + tile.height, 1};
        ID3D11DeviceContext_CopySubresourceRegion(state->context, (ID3D11Resource *)state->readback,
            0, tile.x, tile.y, 0, (ID3D11Resource *)surface, 0, &box);
    }
    ID3D11Texture2D_Release(surface);
    D3D11_MAPPED_SUBRESOURCE mapped;
    hr = ID3D11DeviceContext_Map(state->context, (ID3D11Resource *)state->readback,
        0, D3D11_MAP_READ, 0, &mapped);
    if (FAILED(hr)) return hr;
    for (UINT i = 0; i < count; i++) {
        const youi_dxgi_tile tile = tiles[i];
        const UINT w = tile.width;
        for (UINT row = tile.y; row < tile.y + tile.height; row++) {
            const uint8_t *src = (const uint8_t *)mapped.pData + (size_t)row * mapped.RowPitch + (size_t)tile.x * 4;
            uint8_t *dst = rgba + ((size_t)row * width + tile.x) * 4;
            for (UINT col = 0; col < w; col++, src += 4, dst += 4) {
                uint32_t p;
                memcpy(&p, src, sizeof(p));
                uint32_t out = (p & 0x0000FF00u) | ((p & 0x00FF0000u) >> 16) | ((p & 0x000000FFu) << 16) | 0xFF000000u;
                memcpy(dst, &out, sizeof(out));
            }
        }
    }
    ID3D11DeviceContext_Unmap(state->context, (ID3D11Resource *)state->readback, 0);
    return S_OK;
}

HRESULT youi_dxgi_read(youkaidxgi *state, UINT wait_ms, int64_t fence, UINT x, UINT y,
    UINT width, UINT height, const youi_dxgi_tile *tiles, UINT count, uint8_t *rgba) {
    DXGI_OUTDUPL_FRAME_INFO info;
    IDXGIResource *resource = NULL;
    HRESULT hr = IDXGIOutputDuplication_AcquireNextFrame(state->output, wait_ms, &info, &resource);
    if (hr == DXGI_ERROR_WAIT_TIMEOUT) return S_FALSE;
    if (FAILED(hr)) return hr;
    if (info.ProtectedContentMaskedOut) {
        hr = E_ACCESSDENIED;
    } else if (info.LastPresentTime.QuadPart == 0 || info.LastPresentTime.QuadPart <= fence) {
        hr = S_FALSE;
    } else {
        hr = read_regions(state, resource, x, y, width, height, tiles, count, rgba);
    }
    IDXGIResource_Release(resource);
    HRESULT release = IDXGIOutputDuplication_ReleaseFrame(state->output);
    return SUCCEEDED(hr) && FAILED(release) ? release : hr;
}
