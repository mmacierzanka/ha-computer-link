#pragma once

#include <QByteArray>
#include <QJsonObject>
#include <QString>

#include <windows.h>

#include <chrono>
#include <functional>
#include <memory>

struct AdminAnswer {
    enum Outcome {
        Answered,
        Refused, // the user dismissed the UAC prompt
        Failed, // the helper didn't start, didn't connect or closed the connection without an answer
    };

    Outcome outcome = Failed;
    int status = 0; // 0 when the service isn't running or isn't the real one
    QJsonObject body;
};

// Starts the helper with these arguments and returns an error of Windows. Runs on a thread of its own.
using HelperLaunch = std::function<DWORD(const QString &id, const QString &sid)>;

// Serves one request to the helper, see "Elevated helper on Windows" in docs/api.md. Blocks until the end, or until
// `cancel`, an event, is set.
AdminAnswer sendAdminRequest(const QByteArray &method, const QString &path, const QByteArray &body,
                             const HelperLaunch &launch, const std::shared_ptr<void> &cancel,
                             std::chrono::milliseconds patience = std::chrono::seconds(15));
