#include "singleinstance.h"

#include <QWinEventNotifier>

#include <windows.h>

#include <winrt/base.h>

struct SingleInstance::Private {
    // Both only within the session of the user.
    winrt::handle lock{CreateMutexW(nullptr, FALSE, L"Local\\" APP_ID)};
    winrt::handle activation{CreateEventW(nullptr, FALSE, FALSE, L"Local\\" APP_ID ".activate")};
    QWinEventNotifier activated;
};

// Windows itself lets a program that the user has just started bring its window to the front.
QString SingleInstance::launchToken()
{
    return {};
}

void SingleInstance::discardLaunchToken()
{
}

SingleInstance::SingleInstance(const QString &)
    : d(std::make_unique<Private>())
{
    connect(&d->activated, &QWinEventNotifier::activated, this, &SingleInstance::activated);
}

SingleInstance::~SingleInstance() = default;

bool SingleInstance::acquire(bool activate)
{
    if (!d->lock || !d->activation)
        return true;
    // The other instance can end without release(), then the wait ends with WAIT_ABANDONED.
    const auto isFree = [this](DWORD wait) {
        const DWORD result = WaitForSingleObject(d->lock.get(), wait);
        return result == WAIT_OBJECT_0 || result == WAIT_ABANDONED;
    };
    bool acquired = isFree(0);
    if (!acquired && activate) {
        AllowSetForegroundWindow(ASFW_ANY); // passes on the right of this launch
        SetEvent(d->activation.get());
        acquired = isFree(1000); // it may have been just quitting
    }
    if (acquired) {
        d->activated.setHandle(d->activation.get());
        d->activated.setEnabled(true);
    }
    return acquired;
}

void SingleInstance::release()
{
    d->activated.setEnabled(false);
    ReleaseMutex(d->lock.get());
}
