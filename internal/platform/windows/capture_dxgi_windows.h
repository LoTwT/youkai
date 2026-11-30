#ifndef YOUKAI_CAPTURE_DXGI_H
#define YOUKAI_CAPTURE_DXGI_H

#include <windows.h>
#include <stdint.h>

typedef struct youkaidxgi youkaidxgi;
typedef struct { UINT x, y, width, height; } youi_dxgi_tile;

HRESULT youi_dxgi_open(youkaidxgi **out, LONG left, LONG top, LONG right, LONG bottom);
int64_t youi_dxgi_fence(int64_t elapsed_ns);
HRESULT youi_dxgi_read(youkaidxgi *state, UINT wait_ms, int64_t fence,
    UINT x, UINT y, UINT width, UINT height, const youi_dxgi_tile *tiles, UINT count, uint8_t *rgba);
void youi_dxgi_close(youkaidxgi *state);

#endif
