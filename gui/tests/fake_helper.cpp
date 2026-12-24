// Stands in for ha-computer-linkd.exe. With "--admin-request <id> <sid>" it answers by the request, without a service.
// With "--control-service <operation>" it only writes the operation to a file next to it
// and fails, except to enable.

#include <windows.h>

#include <fstream>
#include <string>

int wmain(int argc, wchar_t *argv[])
{
    if (argc == 3 && std::wstring(argv[1]) == L"--control-service") {
        std::wofstream(std::wstring(argv[0]) + L".operation") << argv[2];
        return std::wstring(argv[2]) == L"enable" ? ERROR_SUCCESS : ERROR_ACCESS_DENIED;
    }
    if (argc != 4 || std::wstring(argv[1]) != L"--admin-request")
        return 1;
    const std::wstring name = LR"(\\.\pipe\ha-computer-link-request-)" + std::wstring(argv[2]);
    const HANDLE pipe = CreateFileW(name.c_str(), GENERIC_READ | GENERIC_WRITE, 0, nullptr, OPEN_EXISTING,
                                    SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION, nullptr);
    if (pipe == INVALID_HANDLE_VALUE)
        return 1;
    DWORD count = 0;
    const std::string hello = "{\"ready\":true}\n";
    WriteFile(pipe, hello.data(), DWORD(hello.size()), &count, nullptr);
    char buffer[4096];
    if (!ReadFile(pipe, buffer, sizeof buffer, &count, nullptr))
        return 1;
    const std::string request(buffer, count);
    std::string answer;
    if (request == R"({"body":{"shutdown_delay_seconds":30},"method":"PATCH","path":"/v1/settings"})" "\n")
        answer = R"({"status":200,"body":{"shutdown_delay_seconds":30}})" "\n";
    else if (request.find(R"("path":"/v1/pairing")") != std::string::npos && request.find("POST") != std::string::npos)
        answer = R"({"status":null,"body":null})" "\n";
    else
        return 0; // like after a request that isn't one for administrators
    WriteFile(pipe, answer.data(), DWORD(answer.size()), &count, nullptr);
    FlushFileBuffers(pipe);
    return 0;
}
