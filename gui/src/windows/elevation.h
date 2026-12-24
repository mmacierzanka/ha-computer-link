#pragma once

#include <QString>

#include <windows.h>

// Starts a program as administrator, without a window. Blocks while the UAC prompt is open, so it needs a thread of its
// own. Returns an error of Windows, ERROR_CANCELLED when the user dismissed the prompt. The caller closes `process`.
DWORD runElevated(const QString &program, const QString &arguments, HWND window, HANDLE *process = nullptr);

// The window that the UAC prompt belongs to. Without one, Windows may show the prompt only in the taskbar.
HWND promptParent();

// The directory of the programs of Windows, asked from Windows itself and not from the environment.
QString systemDirectory();
