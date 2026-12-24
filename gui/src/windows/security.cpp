#include "security.h"

#include <winrt/base.h>

#include <aclapi.h>
#include <sddl.h>

namespace
{
QString toString(PSID sid)
{
    LPWSTR text = nullptr;
    if (!sid || !ConvertSidToStringSidW(sid, &text))
        return {};
    const QString result = QString::fromWCharArray(text);
    LocalFree(text);
    return result;
}
}

QString ownUser()
{
    winrt::handle token;
    alignas(TOKEN_USER) BYTE buffer[sizeof(TOKEN_USER) + SECURITY_MAX_SID_SIZE];
    DWORD size = 0;
    if (!OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, token.put())
        || !GetTokenInformation(token.get(), TokenUser, buffer, sizeof buffer, &size))
        return {};
    return toString(reinterpret_cast<const TOKEN_USER *>(buffer)->User.Sid);
}

QString ownerOf(HANDLE pipe)
{
    PSID owner = nullptr;
    PSECURITY_DESCRIPTOR descriptor = nullptr;
    if (GetSecurityInfo(pipe, SE_KERNEL_OBJECT, OWNER_SECURITY_INFORMATION, &owner, nullptr, nullptr, nullptr,
                        &descriptor)
        != ERROR_SUCCESS)
        return {};
    const QString result = toString(owner);
    LocalFree(descriptor);
    return result;
}
