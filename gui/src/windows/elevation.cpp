#include "elevation.h"

#include <QDir>
#include <QGuiApplication>
#include <QWindow>

#include <objbase.h>
#include <shellapi.h>

DWORD runElevated(const QString &program, const QString &arguments, HWND window, HANDLE *process)
{
    const HRESULT initialized = CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE);
    const std::wstring file = QDir::toNativeSeparators(program).toStdWString();
    const std::wstring parameters = arguments.toStdWString();
    SHELLEXECUTEINFOW info{};
    info.cbSize = sizeof info;
    info.fMask = SEE_MASK_NOASYNC | SEE_MASK_FLAG_NO_UI | (process ? SEE_MASK_NOCLOSEPROCESS : 0);
    info.hwnd = window;
    info.lpVerb = L"runas";
    info.lpFile = file.c_str();
    info.lpParameters = parameters.c_str();
    info.nShow = SW_HIDE;
    const DWORD error = ShellExecuteExW(&info) ? ERROR_SUCCESS : GetLastError();
    if (process)
        *process = info.hProcess;
    if (SUCCEEDED(initialized))
        CoUninitialize();
    return error;
}

HWND promptParent()
{
    const QWindow *window = QGuiApplication::focusWindow();
    return window ? reinterpret_cast<HWND>(window->winId()) : nullptr;
}

QString systemDirectory()
{
    wchar_t path[MAX_PATH];
    return QString::fromWCharArray(path, int(GetSystemDirectoryW(path, MAX_PATH)));
}
