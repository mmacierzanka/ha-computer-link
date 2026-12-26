#include "trayicon.h"

#include <QApplication>
#include <QMenu>
#include <QSystemTrayIcon>

struct TrayIcon::Private {
    QSystemTrayIcon icon;
};

QIcon TrayIcon::stateIcon(bool connected)
{
    // In color, because the taskbar may be light or dark. Gray while the service isn't running.
    const QIcon icon = QApplication::windowIcon();
    if (connected)
        return icon;
    QIcon gray;
    for (const int size : {16, 20, 24, 28, 32, 40, 48, 64})
        gray.addPixmap(icon.pixmap(QSize(size, size), 1.0, QIcon::Disabled));
    return gray;
}

TrayIcon::TrayIcon(QMenu *menu, QObject *parent)
    : QObject(parent)
    , d(std::make_unique<Private>())
{
    d->icon.setContextMenu(menu);
    connect(menu, &QMenu::aboutToShow, this, &TrayIcon::menuAboutToShow);
    connect(&d->icon, &QSystemTrayIcon::activated, this, [this](QSystemTrayIcon::ActivationReason reason) {
        if (reason == QSystemTrayIcon::Trigger)
            Q_EMIT activated();
    });
}

TrayIcon::~TrayIcon() = default;

void TrayIcon::setIcon(const QIcon &icon)
{
    d->icon.setIcon(icon);
}

void TrayIcon::setToolTip(const QString &text)
{
    d->icon.setToolTip(text);
}

// The user chooses in the settings of the taskbar which icons are always visible.
void TrayIcon::setRelevant(bool)
{
}

void TrayIcon::show()
{
    d->icon.show();
}
