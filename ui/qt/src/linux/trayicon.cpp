#include "trayicon.h"

#include "desktop.h"

#include <KStatusNotifierItem>

#include <QApplication>
#include <QMenu>
#include <QSystemTrayIcon>

using namespace Qt::StringLiterals;

// Both are children of the TrayIcon.
struct TrayIcon::Private {
    QSystemTrayIcon *icon = nullptr; // not shown in Plasma
    // Plasma hides an icon only if it says that it isn't relevant now, which QSystemTrayIcon can't. Null elsewhere,
    // because other panels may hide such an icon completely, with its menu.
    KStatusNotifierItem *plasmaIcon = nullptr;
};

QIcon TrayIcon::stateIcon(bool connected)
{
    // By name, so that the panel draws it in its own colors.
    return QIcon::fromTheme(connected ? QStringLiteral(APP_ID "-symbolic") : QStringLiteral(APP_ID "-offline-symbolic"),
                            QApplication::windowIcon());
}

TrayIcon::TrayIcon(QMenu *menu, QObject *parent)
    : QObject(parent)
    , d(std::make_unique<Private>())
{
    d->icon = new QSystemTrayIcon(this);
    if (isDesktop("KDE"_L1)) {
        // Plasma's platform theme gives QSystemTrayIcon this same default ID, so the settings of the icon stay valid.
        d->plasmaIcon = new KStatusNotifierItem(this);
        d->plasmaIcon->setStandardActionsEnabled(false);
        d->plasmaIcon->contextMenu()->clear(); // it starts with the name of the program
        d->plasmaIcon->contextMenu()->addActions(menu->actions());
        connect(d->plasmaIcon->contextMenu(), &QMenu::aboutToShow, this, &TrayIcon::menuAboutToShow);
        connect(d->plasmaIcon, &KStatusNotifierItem::activateRequested, this, &TrayIcon::activated);
    } else {
        d->icon->setContextMenu(menu);
        connect(menu, &QMenu::aboutToShow, this, &TrayIcon::menuAboutToShow);
        connect(d->icon, &QSystemTrayIcon::activated, this, [this](QSystemTrayIcon::ActivationReason reason) {
            if (reason == QSystemTrayIcon::Trigger)
                Q_EMIT activated();
        });
    }
}

TrayIcon::~TrayIcon() = default;

void TrayIcon::setIcon(const QIcon &icon)
{
    if (!d->plasmaIcon) {
        d->icon->setIcon(icon);
    } else if (icon.name().isEmpty()) {
        d->plasmaIcon->setIconByPixmap(icon);
        d->plasmaIcon->setToolTipIconByPixmap(icon);
    } else {
        d->plasmaIcon->setIconByName(icon.name());
        d->plasmaIcon->setToolTipIconByName(icon.name());
    }
}

void TrayIcon::setToolTip(const QString &text)
{
    if (d->plasmaIcon)
        d->plasmaIcon->setToolTipTitle(text);
    else
        d->icon->setToolTip(text);
}

void TrayIcon::setRelevant(bool relevant)
{
    if (d->plasmaIcon)
        d->plasmaIcon->setStatus(relevant ? KStatusNotifierItem::Active : KStatusNotifierItem::Passive);
}

void TrayIcon::show()
{
    if (!d->plasmaIcon)
        d->icon->show();
}
