#include "settingswindow.h"

#include "pairingdialog.h"
#include "singleinstance.h"
#include "systemstab.h"

#include <QApplication>
#include <QCheckBox>
#include <QClipboard>
#include <QDesktopServices>
#include <QDialogButtonBox>
#include <QFormLayout>
#include <QGroupBox>
#include <QJsonArray>
#include <QLabel>
#include <QLineEdit>
#include <QMessageBox>
#include <QProxyStyle>
#include <QPushButton>
#include <QRegularExpression>
#include <QResizeEvent>
#include <QScreen>
#include <QScrollArea>
#include <QScrollBar>
#include <QShortcut>
#include <QShowEvent>
#include <QSpinBox>
#include <QStyleOptionFrame>
#include <QTabBar>
#include <QTabWidget>
#include <QTextDocumentFragment>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
QHBoxLayout *createRow(QWidget *value, QWidget *button)
{
    auto *row = new QHBoxLayout;
    row->addWidget(value, 1);
    row->addWidget(button, 0, Qt::AlignTop);
    return row;
}

// addRow() binds the label only when the field is a widget, not a layout.
void addRow(QFormLayout *form, const QString &text, QWidget *value, QWidget *button)
{
    auto *label = new QLabel(text);
    label->setBuddy(value);
    form->addRow(label, createRow(value, button));
}

QFormLayout *createForm(QWidget *parent)
{
    auto *form = new QFormLayout(parent);
    form->setFieldGrowthPolicy(QFormLayout::ExpandingFieldsGrow);
    return form;
}

// Moves the text of a field without a frame to where a label has it. How far it is from there depends on the style.
void alignWithLabels(QLineEdit *field)
{
    constexpr int innerMargin = 2; // QLineEdit always adds it and doesn't tell
    QStyleOptionFrame option;
    option.initFrom(field);
    const QRect contents = field->style()->subElementRect(QStyle::SE_LineEditContents, &option, field);
    field->setTextMargins(-contents.left() - innerMargin, 0, 0, 0);
}

// Selects its text when the keyboard reaches it, which shows the focus and lets Ctrl+C copy it and Enter open a link.
class SelectingLabel : public QLabel
{
public:
    SelectingLabel(Qt::TextFormat format, Qt::TextInteractionFlags flags)
    {
        setTextFormat(format);
        setWordWrap(true);
        setTextInteractionFlags(flags);
        setFocusPolicy(Qt::StrongFocus);
    }

protected:
    void focusInEvent(QFocusEvent *event) override
    {
        QLabel::focusInEvent(event);
        if (event->reason() == Qt::TabFocusReason || event->reason() == Qt::BacktabFocusReason)
            selectText();
    }

    void changeEvent(QEvent *event) override
    {
        QLabel::changeEvent(event);
        if (event->type() == QEvent::PaletteChange && textFormat() == Qt::RichText) {
            const QString html = text();
            const bool wasSelected = hasSelectedText();
            clear();
            setText(html); // a link keeps the color that it had when the text was set
            if (wasSelected)
                selectText();
        }
    }

private:
    void selectText()
    {
        QString selected = text();
        QString all = selected;
        if (textFormat() == Qt::RichText) { // only the link, because Enter opens what the selection starts with
            static const QRegularExpression link(u"<a [^>]*>(.*)</a>"_s);
            selected = link.match(all).captured(1);
            all = QTextDocumentFragment::fromHtml(all).toPlainText();
        }
        setSelection(int(all.indexOf(selected)), int(selected.size()));
    }
};

// Opens a page of GitHub.
class GitHubButton : public QPushButton
{
public:
    explicit GitHubButton(const QString &text)
        : QPushButton(text)
    {
        updateIcon();
    }

protected:
    void changeEvent(QEvent *event) override
    {
        QPushButton::changeEvent(event);
        if (event->type() == QEvent::PaletteChange)
            updateIcon();
    }

private:
    void updateIcon()
    {
        const bool isLight = palette().color(QPalette::ButtonText).lightness() > 127;
        setIcon(QIcon(isLight ? u":/icons/GitHub_Invertocat_White.svg"_s : u":/icons/GitHub_Invertocat_Black.svg"_s));
    }
};

// The style of Windows 10 moves the labels of the other tabs down by this much, but adds no height for it, so it cuts
// off the bottom of the letters.
class UnshiftedTabStyle : public QProxyStyle
{
public:
    using QProxyStyle::QProxyStyle;

    int pixelMetric(PixelMetric metric, const QStyleOption *option, const QWidget *widget) const override
    {
        return metric == PM_TabBarTabShiftVertical ? 0 : QProxyStyle::pixelMetric(metric, option, widget);
    }
};
}

SettingsWindow::SettingsWindow(AgentClient *client, ServiceControl *service, QWidget *parent)
    : QDialog(parent, Qt::Window)
    , m_client(client)
    , m_service(service)
{
    setWindowTitle(tr("Settings"));

    m_restartError = new MessageArea;
    m_message = new MessageArea;

    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Save | QDialogButtonBox::Close);
    m_save = buttons->button(QDialogButtonBox::Save);
    m_save->setText(tr("Sa&ve")); // in Plasma the standard text has the same mnemonic as the service button
    connect(m_save, &QPushButton::clicked, this, &SettingsWindow::applyChanges);
    m_close = buttons->button(QDialogButtonBox::Close);
    connect(buttons, &QDialogButtonBox::rejected, this, &QDialog::reject);

    m_systems = new SystemsTab;
    connect(m_systems, &SystemsTab::edited, this, &SettingsWindow::updateButtons);

    m_tabs = new QTabWidget;
    if (const QString name = style()->name(); name == u"windowsvista") {
        auto *tabStyle = new UnshiftedTabStyle(name);
        tabStyle->setParent(m_tabs);
        m_tabs->tabBar()->setStyle(tabStyle);
    }
    m_scrolls = {createTab({createServiceSection(), createHomeAssistantSection(), createNotificationsSection()}),
                 createTab({createShutdownSection(), createScreenSection(), createWakeOnLanSection()}),
                 createTab({m_systems}), createTab({createAboutSection()})};
    m_tabs->addTab(m_scrolls[General], tr("&General"));
    m_tabs->addTab(m_scrolls[Power], QString());
    m_tabs->addTab(m_scrolls[Systems], tr("Other s&ystems"));
    m_tabs->addTab(m_scrolls[About], tr("A&bout"));
    m_tabs->setTabVisible(Systems, false); // until the service answers that it knows them
    updateScreenSection();
    connect(m_tabs, &QTabWidget::currentChanged, this, [this] {
        m_tabChoice.setRemainingTime(0);
        m_tabs->tabBar()->setFocus(); // Qt would choose the first button, which disables the service
        focusNextStep();
    });
    // The tab widget handles these keys only while the focus is inside it. QKeySequence::NextChild lacks them in Plasma.
    const auto turn = [this](int step) {
        int index = m_tabs->currentIndex();
        do
            index = (index + step + m_tabs->count()) % m_tabs->count();
        while (!m_tabs->isTabVisible(index));
        m_tabs->setCurrentIndex(index);
    };
    connect(new QShortcut(Qt::CTRL | Qt::Key_Tab, this), &QShortcut::activated, this, [turn] { turn(1); });
    connect(new QShortcut(Qt::CTRL | Qt::SHIFT | Qt::Key_Backtab, this), &QShortcut::activated, this,
            [turn] { turn(-1); });

    auto *layout = new QVBoxLayout(this);
    layout->addWidget(m_tabs, 1);
    layout->addWidget(m_restartError);
    layout->addWidget(m_message);
    layout->addWidget(buttons);
    m_save->setDefault(true); // works only once the button is in the window

    m_clock.setInterval(250ms); // once a second would skip some seconds
    connect(&m_clock, &QTimer::timeout, this, &SettingsWindow::updateTimes);
    connect(client, &AgentClient::changed, this, &SettingsWindow::updateState);
    connect(service, &ServiceControl::changed, this, &SettingsWindow::updateState);
    m_launch.setSingleShot(true);
    connect(&m_launch, &QTimer::timeout, this, &SettingsWindow::present);
    connect(client, &AgentClient::changed, this, &SettingsWindow::decideLaunch);
    connect(service, &ServiceControl::changed, this, &SettingsWindow::decideLaunch);

    clearMessage();
    updateState();
    resize(600, m_scrolls[General]->widget()->sizeHint().height() + 80);
}

// Scrolls on small screens, while the tabs, the message and the buttons stay visible.
QScrollArea *SettingsWindow::createTab(const QList<QWidget *> &sections)
{
    auto *content = new QWidget;
    auto *layout = new QVBoxLayout(content);
    for (QWidget *section : sections) {
        layout->addWidget(section);
        section->installEventFilter(this);
    }
    layout->addStretch();
    content->installEventFilter(this);
    auto *scroll = new QScrollArea;
    scroll->setFrameShape(QFrame::NoFrame);
    scroll->setFocusPolicy(Qt::NoFocus);
    scroll->setHorizontalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
    scroll->setWidgetResizable(true);
    scroll->setWidget(content);
    // Lets the background of the tab through.
    scroll->viewport()->setAutoFillBackground(false);
    content->setAutoFillBackground(false);
    return scroll;
}

QWidget *SettingsWindow::createServiceSection()
{
    auto *section = new QGroupBox(tr("Service"));
    m_serviceState = createValueLabel();
    m_serviceButton = new QPushButton;
    connect(m_serviceButton, &QPushButton::clicked, this, &SettingsWindow::changeService);
    auto *note = createValueLabel();
    note->setText(tr("The service starts with the computer and the tray icon appears after you log in."));
    auto *form = createForm(section);
    addRow(form, tr("State:"), m_serviceState, m_serviceButton);
    form->addRow(note);
    return section;
}

QWidget *SettingsWindow::createHomeAssistantSection()
{
    auto *section = new QGroupBox(tr("Home Assistant"));
    m_connection = createValueLabel();
    m_connectionError = createValueLabel();
    // Not a label, so that a long address doesn't widen the window and the keyboard can reach it.
    m_address = new QLineEdit;
    m_address->setReadOnly(true);
    m_address->setFrame(false);
    QPalette palette;
    palette.setBrush(QPalette::Base, Qt::transparent); // looks like text, not like a field to fill in
    m_address->setPalette(palette);
    m_unencrypted = new MessageArea;
    m_pair = new QPushButton;
    connect(m_pair, &QPushButton::clicked, this, &SettingsWindow::openPairing);
    m_disconnect = new QPushButton(tr("&Disconnect…"));
    connect(m_disconnect, &QPushButton::clicked, this, &SettingsWindow::disconnectFromHomeAssistant);
    auto *buttons = new QHBoxLayout;
    buttons->addStretch();
    buttons->addWidget(m_pair);
    buttons->addWidget(m_disconnect);
    m_homeAssistantForm = createForm(section);
    m_homeAssistantForm->addRow(tr("State:"), m_connection);
    m_homeAssistantForm->addRow(tr("Last error:"), m_connectionError);
    m_homeAssistantForm->addRow(tr("Address:"), m_address);
    m_homeAssistantForm->addRow(m_unencrypted);
    m_homeAssistantForm->addRow(buttons);
    return section;
}

QWidget *SettingsWindow::createNotificationsSection()
{
    auto *section = new QGroupBox(tr("Notifications"));
    m_allowNotifications = new QCheckBox(tr("Show &notifications from Home Assistant"));
    connect(m_allowNotifications, &QCheckBox::toggled, this, &SettingsWindow::updateButtons);
    auto *note = createValueLabel();
    note->setText(tr("Warnings about a shutdown or restart are always shown."));
    m_allowNotifications->setAccessibleDescription(note->text());
    auto *form = createForm(section);
    form->addRow(m_allowNotifications);
    form->addRow(note);
    m_notifications = section;
    return section;
}

QWidget *SettingsWindow::createScreenSection()
{
    auto *section = new QGroupBox(tr("Screen lock"));
    m_allowUnlock = new QCheckBox(tr("Allow Home Assistant to &unlock the screen"));
    connect(m_allowUnlock, &QCheckBox::toggled, this, &SettingsWindow::updateButtons);
    m_unlockWarning = createValueLabel();
    auto *form = createForm(section);
    form->addRow(m_allowUnlock);
    form->addRow(m_unlockWarning);
    m_screen = section;
    return section;
}

QWidget *SettingsWindow::createShutdownSection()
{
    auto *section = new QGroupBox(tr("Shutdown and restart"));
    m_pending = createValueLabel();
    m_cancel = new QPushButton;
    connect(m_cancel, &QPushButton::clicked, this, &SettingsWindow::cancelShutdown);
    const auto createDelay = [this] {
        auto *box = new QSpinBox;
        box->setRange(5, 600);
        box->setSuffix(tr(" s"));
        connect(box, &QSpinBox::valueChanged, this, &SettingsWindow::updateButtons);
        return box;
    };
    m_shutdownDelay = createDelay();
    m_restartDelay = createDelay();
    m_restartIntoDelay = createDelay();
    // Separate from the countdowns so their long labels don't push the pending text and cancel button out of the window.
    auto *pendingForm = createForm(nullptr);
    addRow(pendingForm, tr("Pending:"), m_pending, m_cancel);
    m_shutdownForm = createForm(nullptr);
    m_shutdownForm->addRow(tr("&Shutdown countdown:"), m_shutdownDelay);
    m_shutdownForm->addRow(tr("Res&tart countdown:"), m_restartDelay);
    m_shutdownForm->addRow(tr("System s&witch countdown:"), m_restartIntoDelay);
    auto *layout = new QVBoxLayout(section);
    layout->addLayout(pendingForm);
    layout->addLayout(m_shutdownForm);
    return section;
}

QWidget *SettingsWindow::createWakeOnLanSection()
{
    auto *section = new QGroupBox(tr("Wake-on-LAN"));
    m_wakeOnLan = createValueLabel();
    m_wakeOnLan->setTextFormat(Qt::RichText);
    m_wakeOnLan->setTextInteractionFlags(Qt::TextBrowserInteraction);
    m_wakeOnLan->setOpenExternalLinks(true);
    m_interface = createValueLabel();
    m_mac = createValueLabel();
    m_copyMac = new QPushButton(tr("C&opy"));
    m_copyMac->setAccessibleName(tr("Copy the MAC address"));
    connect(m_copyMac, &QPushButton::clicked, this, [this] { QApplication::clipboard()->setText(m_mac->text()); });
    m_wakeOnLanForm = createForm(section);
    if constexpr (ServiceInfo::ReportsWakeOnLan)
        m_wakeOnLanForm->addRow(tr("State:"), m_wakeOnLan);
    m_wakeOnLanForm->addRow(tr("Interface:"), m_interface);
    addRow(m_wakeOnLanForm, tr("MAC address:"), m_mac, m_copyMac);
    if constexpr (!ServiceInfo::ReportsWakeOnLan)
        m_wakeOnLanForm->addRow(m_wakeOnLan); // only the note about Wi-Fi
    return section;
}

QWidget *SettingsWindow::createAboutSection()
{
    auto *section = new QWidget;
    auto *icon = new QLabel;
    icon->setPixmap(QIcon(u":/icons/%1.svg"_s.arg(QStringLiteral(APP_ID))).pixmap(64));
    auto *title = new QLabel(u"HA Computer Link"_s);
    QFont font = title->font();
    font.setPointSizeF(font.pointSizeF() * 1.5);
    font.setBold(true);
    title->setFont(font);
    m_version = new SelectingLabel(Qt::PlainText, Qt::TextSelectableByMouse | Qt::TextSelectableByKeyboard);
    const auto open = [this](const QString &address) {
        if (!QDesktopServices::openUrl(QUrl(address)))
            showMessage(MessageArea::Warning, tr("The browser couldn't be opened. The address is %1").arg(address));
    };
    auto *author = new SelectingLabel(Qt::RichText, Qt::TextBrowserInteraction);
    author->setText(tr("Created by %1").arg(u"<a href=\"https://github.com/mmacierzanka\">Marcin Macierzanka</a>"));
    connect(author, &QLabel::linkActivated, this, open);
    auto *program = new GitHubButton(u"GitHub"_s);
    auto *integration = new GitHubButton(tr("GitHub (integration)"));
    program->setToolTip(u"https://github.com/mmacierzanka/ha-computer-link"_s);
    integration->setToolTip(u"https://github.com/mmacierzanka/ha-computer-link-integration"_s);
    auto *buttons = new QHBoxLayout;
    for (QPushButton *button : {program, integration}) {
        connect(button, &QPushButton::clicked, this, [open, button] { open(button->toolTip()); });
        buttons->addWidget(button);
    }
    buttons->addStretch();
    auto *texts = new QVBoxLayout;
    texts->addWidget(title);
    texts->addWidget(m_version);
    texts->addWidget(author);
    texts->addLayout(buttons);
    auto *layout = new QHBoxLayout(section);
    layout->setSpacing(16);
    layout->addWidget(icon, 0, Qt::AlignTop);
    layout->addLayout(texts, 1);
    return section;
}

void SettingsWindow::present()
{
    m_launch.stop();
    setWindowState(windowState() & ~Qt::WindowMinimized);
    if (!isVisible()) // Qt 6.8 would send another show event to an open window, which resets the fields and the tab
        show();
    raise();
    activateWindow();
}

void SettingsWindow::presentUnlessPaired()
{
    m_launch.start(3s);
    decideLaunch();
}

void SettingsWindow::decideLaunch()
{
    if (!m_launch.isActive())
        return;
    if (m_client->isConnected() && m_client->status()[u"home_assistant"][u"url"].isString()) {
        m_launch.stop();
        SingleInstance::discardLaunchToken();
    } else if (m_client->isConnected() || m_service->info().stopped()) {
        present();
    }
}

void SettingsWindow::showEvent(QShowEvent *event)
{
    QDialog::showEvent(event);
    m_clock.start();
    if (event->spontaneous())
        return;
    alignWithLabels(m_address);
    m_tabs->setCurrentIndex(General);
    m_tabChoice.setRemainingTime(1000);
    // Unsaved changes from the last time are dropped.
    fillFields(m_settings, false);
    clearMessage();
    m_enableFocused = false;
    m_pairFocused = false;
    m_close->setFocus(); // not on the first button, which disables the service
    m_wasConnected = false; // loads the settings again
    m_unencrypted->clear(); // announces the warning again
    updateState();
    growToFit();
}

void SettingsWindow::hideEvent(QHideEvent *event)
{
    QDialog::hideEvent(event);
    m_clock.stop();
}

bool SettingsWindow::event(QEvent *event)
{
    const bool result = QDialog::event(event);
    // Another width may wrap the text differently, for which there is no layout request.
    if (event->type() == QEvent::LayoutRequest
        || (event->type() == QEvent::Resize && static_cast<QResizeEvent *>(event)->oldSize().width() != width()))
        growToFit();
    // The service doesn't tell when the settings change, so read them again when the user comes back to the window.
    if (event->type() == QEvent::WindowActivate && m_client->isConnected() && !m_loading && !m_waiting)
        loadSettings();
    return result;
}

bool SettingsWindow::eventFilter(QObject *watched, QEvent *event)
{
    if (event->type() == QEvent::LayoutRequest) {
        static_cast<QWidget *>(watched)->layout()->activate(); // Qt doesn't do it in a hidden tab
        QMetaObject::invokeMethod(this, &SettingsWindow::growToFit, Qt::QueuedConnection);
    }
    return QDialog::eventFilter(watched, event);
}

// Keeps the window large enough for its text, as far as the screen allows. Leaves a larger size alone.
void SettingsWindow::growToFit()
{
    if (!isVisible()) // the sizes aren't final yet
        return;
    // Only the visible tab has its final size, but the others get the same.
    const QScrollArea *current = m_scrolls[m_tabs->currentIndex()];
    int contentWidth = 0;
    int contentHeight = 0;
    for (const QScrollArea *scroll : std::as_const(m_scrolls)) {
        contentWidth = qMax(contentWidth, scroll->widget()->minimumSizeHint().width());
        if (scroll != m_scrolls[Systems]) // many systems would fill the screen, so it scrolls instead
            contentHeight = qMax(contentHeight, scroll->widget()->layout()->totalHeightForWidth(current->width()));
    }
    setMinimumWidth(qMax(contentWidth + current->verticalScrollBar()->sizeHint().width() + width() - current->width(),
                         m_tabs->tabBar()->sizeHint().width() + width() - m_tabs->width()));
    const int needed = contentHeight + height() - current->height();
    const int available = screen()->availableGeometry().height() - (frameGeometry().height() - height());
    setMinimumHeight(qMin(needed, available));
}

void SettingsWindow::updateState()
{
    if (!isVisible())
        return;
    const bool connected = m_client->isConnected();
    const bool wasConnected = m_wasConnected;
    if (connected && !m_wasConnected)
        loadSettings();
    m_wasConnected = connected;
    const bool wasRestart = std::exchange(m_wasRestart, m_client->isRestart());
    const QString shown = m_message->text();
    if ((shown == Texts::cancelError(500) || shown == Texts::cancelError(403))
        && (!m_client->shutdownAt().isValid() || m_client->isRestart() != wasRestart))
        clearMessage();

    const ServiceView service = Texts::service(m_service->info(), connected);
    m_action = service.action;
    m_serviceState->setText(service.text);
    if (m_action == ServiceAction::Enable)
        m_serviceButton->setText(service.untilRestart ? tr("&Enable permanently") : tr("Enable &service"));
    else if (m_action == ServiceAction::Disable)
        m_serviceButton->setText(tr("Disable &service"));
    else
        m_serviceButton->setText(tr("Restart &service"));
    m_serviceButton->setVisible(m_action != ServiceAction::None);

    const QJsonObject &status = m_client->status();
    // Different versions are the sign of an unfinished update.
    QString version = tr("Version %1").arg(QStringLiteral(APP_VERSION));
    const QString serviceVersion = connected ? status[u"version"].toString() : QString();
    if (!serviceVersion.isEmpty() && serviceVersion != QStringLiteral(APP_VERSION))
        version += u'\n' + tr("Version of the service: %1").arg(serviceVersion);
    if (version != m_version->text()) // else the selected text would be lost
        m_version->setText(version);
    const QJsonObject network = connected ? status[u"network"].toObject() : QJsonObject();
    const QString unavailable = tr("Unknown while the service isn't running");
    const QJsonObject homeAssistant = connected ? status[u"home_assistant"].toObject() : QJsonObject();
    const QString connection = connected ? Texts::connection(homeAssistant) : unavailable;
    const QJsonValue problem = homeAssistant[u"error"];
    const QString error =
        problem.isObject() ? Texts::connectionError(problem.toObject()) : QString();
    const bool isNews = connection != m_connection->text() || error != m_connectionError->text();
    m_connection->setText(connection);
    m_connectionError->setText(error);
    m_homeAssistantForm->setRowVisible(m_connectionError, !error.isEmpty());
    if (connected && (wasConnected ? isNews : !error.isEmpty()))
        announce(m_connection, connection + u' ' + error);
    const QString url = homeAssistant[u"url"].toString();
    if (url != m_address->text()) {
        m_address->setText(url);
        m_address->setCursorPosition(0);
        if (wasConnected && connected) // another pairing turns off allow_unlock
            loadSettings();
    }
    m_homeAssistantForm->setRowVisible(m_address, !url.isEmpty());
    if (!url.isEmpty() && m_message->text() == Texts::pairingNeeded())
        clearMessage();
    if (!Texts::isUnencrypted(url))
        m_unencrypted->clear();
    else if (m_unencrypted->text().isEmpty())
        m_unencrypted->showMessage(MessageArea::Warning, Texts::unencrypted());
    m_pair->setText(url.isEmpty() ? tr("Pai&r…") : tr("Pai&r again…"));
    m_disconnect->setVisible(!url.isEmpty());
    if constexpr (ServiceInfo::ReportsWakeOnLan) {
        m_wakeOnLan->setText(connected ? Texts::wakeOnLan(status) : unavailable);
    } else {
        m_wakeOnLan->setText(Texts::wifiNote(network));
        m_wakeOnLanForm->setRowVisible(m_wakeOnLan, !m_wakeOnLan->text().isEmpty());
    }
    m_interface->setText(network[u"interface"].toString(tr("–")));
    m_mac->setText(network[u"mac"].toString(tr("–")));

    const QJsonObject restartError = connected ? status[u"restart_into_error"].toObject() : QJsonObject();
    if (restartError.isEmpty()) {
        m_restartError->clear();
    } else {
        const QString text = tr("The computer didn't restart into %1.")
                                 .arg(Texts::breakable(restartError[u"system"].toString()))
                             + u' ' + Texts::restartError(restartError);
        if (text != m_restartError->text()) // else it would be announced again
            m_restartError->showMessage(MessageArea::Warning, text);
    }
    // Home Assistant tells the systems right after connecting.
    const QString state = homeAssistant[u"state"].toString();
    if (std::exchange(m_connectionState, state) != state && wasConnected && connected)
        loadSystems();

    updateTimes();
    updateButtons();
    // When the application has just started, the first status comes after the window has opened.
    if (!m_tabChoice.hasExpired() && (connected || m_client->shutdownAt().isValid())) {
        m_tabChoice.setRemainingTime(0);
        if (m_client->shutdownAt().isValid()) {
            m_tabs->setCurrentIndex(Power);
            m_close->setFocus();
        }
    }
    focusNextStep();
}

void SettingsWindow::updateTimes()
{
    const bool connected = m_client->isConnected();
    const QDateTime now = QDateTime::currentDateTimeUtc();
    const QDateTime at = m_client->shutdownAt();
    if (!connected)
        m_pending->setText(tr("Unknown while the service isn't running"));
    else
        m_pending->setText(at.isValid() ? Texts::countdown(at, now, m_client->isRestart(),
                                                           Texts::breakable(m_client->restartsInto()))
                                        : tr("None"));
}

// Settings that the service doesn't return (e.g. an older version or Windows) aren't offered.
void SettingsWindow::updateScreenSection()
{
    const bool canUnlock = m_settings.isEmpty() ? ServiceInfo::CanUnlock : m_settings.contains(u"allow_unlock");
    m_screen->setVisible(canUnlock);
    m_tabs->setTabText(Power, canUnlock ? tr("&Power && Lock") : tr("&Power"));
    m_notifications->setVisible(m_settings.isEmpty() || m_settings.contains(u"allow_notifications"));
    m_shutdownForm->setRowVisible(m_restartDelay,
                                  m_settings.isEmpty() || m_settings.contains(u"restart_delay_seconds"));
    m_shutdownForm->setRowVisible(m_restartIntoDelay,
                                  m_hasOtherSystems && m_settings.contains(u"restart_into_delay_seconds"));
}

void SettingsWindow::updateButtons()
{
    const bool connected = m_client->isConnected();
    const bool editable = connected && !m_waiting && !m_settings.isEmpty();
    m_serviceButton->setEnabled(!m_waiting);
    m_pair->setEnabled(connected && !m_waiting);
    m_disconnect->setEnabled(connected && !m_waiting);
    m_cancel->setText(m_client->isRestart() ? tr("Cancel &restart") : tr("Cancel s&hutdown"));
    m_cancel->setEnabled(connected && m_client->shutdownAt().isValid());
    m_copyMac->setEnabled(connected && m_client->status()[u"network"].isObject());
    m_shutdownDelay->setEnabled(editable);
    m_restartDelay->setEnabled(editable);
    m_restartIntoDelay->setEnabled(editable);
    m_allowNotifications->setEnabled(editable);
    m_systems->setEditable(editable);
    const bool unencrypted = Texts::isUnencrypted(m_client->status()[u"home_assistant"][u"url"].toString());
    const QString warning = Texts::unlockWarning(unencrypted);
    m_unlockWarning->setText(warning);
    m_allowUnlock->setAccessibleDescription(warning);
    // Over http:// it can only be turned off.
    const bool canAllow = !unencrypted || std::as_const(m_settings)[u"allow_unlock"].toBool();
    if (!canAllow)
        m_allowUnlock->setChecked(false);
    m_allowUnlock->setEnabled(editable && canAllow);
    m_save->setEnabled(editable && !changes().isEmpty());
}

void SettingsWindow::focusNextStep()
{
    if (m_waiting || m_tabs->currentIndex() != General)
        return;
    if (m_action == ServiceAction::Enable) {
        if (!m_enableFocused)
            m_serviceButton->setFocus();
        m_enableFocused = true;
    } else if (m_client->isConnected() && !m_client->status()[u"home_assistant"][u"url"].isString() && !m_pairFocused) {
        m_pairFocused = true;
        m_pair->setFocus();
        showMessage(MessageArea::Information, Texts::pairingNeeded());
    }
}

void SettingsWindow::showMessage(MessageArea::Kind kind, const QString &text)
{
    m_message->showMessage(kind, text);
}

void SettingsWindow::showRequestError(const AgentClient::Reply &reply)
{
    showMessage(reply.status == 403 ? MessageArea::Information : MessageArea::Warning,
                Texts::requestError(reply.status, reply.body));
}

void SettingsWindow::clearMessage()
{
    if (m_waiting)
        showMessage(MessageArea::Information, Texts::waiting());
    else
        m_message->clear();
}

void SettingsWindow::startWaiting()
{
    m_waiting = true;
    m_focusBefore = focusWidget(); // disabling a widget takes the focus away
    updateButtons();
    clearMessage();
}

void SettingsWindow::finishWaiting()
{
    m_waiting = false;
    clearMessage();
    updateButtons();
    if (m_focusBefore && m_focusBefore->isVisible())
        m_focusBefore->setFocus();
    updateState();
}

void SettingsWindow::changeService()
{
    const auto done = [this](const ServiceResult &result) {
        finishWaiting();
        if (result.outcome == ServiceResult::NotAuthorized)
            showMessage(MessageArea::Information, result.message);
        else if (result.outcome == ServiceResult::Failed)
            showMessage(MessageArea::Warning, result.message);
    };
    const ServiceAction action = m_action;
    startWaiting();
    if (action == ServiceAction::Enable)
        m_service->enable(done);
    else if (action == ServiceAction::Disable)
        m_service->disable(done);
    else
        m_service->restart(done);
}

void SettingsWindow::cancelShutdown()
{
    m_client->cancelShutdown([this](const AgentClient::Reply &reply) {
        // Something else may have cancelled it in the meantime.
        if (!reply.ok() && m_client->shutdownAt().isValid())
            showMessage(MessageArea::Warning, Texts::cancelError(reply.status));
    });
}

void SettingsWindow::openPairing()
{
    m_pairing = new PairingDialog(m_client->status()[u"home_assistant"][u"url"].toString(), this);
    m_pairing->setAttribute(Qt::WA_DeleteOnClose);
    connect(m_pairing, &PairingDialog::submitted, this, &SettingsWindow::pair);
    m_pairing->open();
}

void SettingsWindow::pair(const QString &url, const QString &code)
{
    startWaiting();
    m_client->pair(url, code, [this](const AgentClient::Reply &reply) {
        finishWaiting();
        if (reply.ok()) {
            if (m_pairing)
                m_pairing->accept();
            showMessage(MessageArea::Information, tr("Paired with Home Assistant."));
        } else if (m_pairing) {
            m_pairing->showError(reply.body[u"error"][u"code"].toString(),
                                 Texts::requestError(reply.status, reply.body));
        } else { // closed by the user in the meantime
            showRequestError(reply);
        }
    });
}

void SettingsWindow::disconnectFromHomeAssistant()
{
    QMessageBox question(QMessageBox::Warning, tr("Disconnect"), tr("Disconnect from Home Assistant?"),
                         QMessageBox::Cancel, this);
    question.setInformativeText(
        tr("Home Assistant won't be able to control this computer. Connecting again needs a new code."));
    const auto *confirm = question.addButton(tr("&Disconnect"), QMessageBox::AcceptRole);
    question.setDefaultButton(QMessageBox::Cancel);
    question.exec();
    if (question.clickedButton() != confirm)
        return;
    startWaiting();
    m_client->unpair([this](const AgentClient::Reply &reply) {
        if (reply.ok())
            m_pairFocused = true; // the user has just decided against it
        finishWaiting();
        if (!reply.ok()) {
            showRequestError(reply);
            return;
        }
        if (m_pair->isVisible())
            m_pair->setFocus(); // the other button disappears
        showMessage(MessageArea::Information, tr("Disconnected from Home Assistant."));
    });
}

void SettingsWindow::loadSettings()
{
    m_loading = true;
    m_client->loadSettings([this](const AgentClient::Reply &reply) {
        m_loading = false;
        if (!reply.ok()) {
            showRequestError(reply);
            return;
        }
        fillFields(reply.body, true);
        updateButtons();
        loadSystems();
    });
}

void SettingsWindow::loadSystems()
{
    if (!m_settings.contains(u"boot_entries")) { // an older service
        m_hasOtherSystems = false;
        updateScreenSection();
        updateButtons();
        return;
    }
    m_client->loadSystems([this](const AgentClient::Reply &reply) {
        if (reply.ok()) {
            m_hasOtherSystems = !reply.body[u"systems"].toArray().isEmpty();
            m_systems->setSystems(reply.body, m_client->status());
        } else if (reply.status == 404) {
            m_hasOtherSystems = false;
        } else {
            showRequestError(reply);
        }
        if (reply.ok() || reply.status == 404) {
            m_tabs->setTabVisible(Systems, reply.ok());
            updateScreenSection();
            updateButtons();
        }
    });
}

void SettingsWindow::fillFields(QJsonObject settings, bool keepEdits)
{
    const QJsonObject old = std::exchange(m_settings, std::move(settings));
    if (!m_settings.contains(u"boot_entries")) {
        m_hasOtherSystems = false;
        m_tabs->setTabVisible(Systems, false);
    }
    updateScreenSection();
    m_systems->setStored(std::as_const(m_settings)[u"boot_entries"].toObject(), keepEdits);
    // While a number is only half typed, the field still has the old value, which would look like a change to save.
    const auto fillDelay = [&](QSpinBox *box, const QString &key) {
        if (!m_settings.contains(key))
            return;
        if (keepEdits && old.contains(key) && !box->hasAcceptableInput())
            m_settings[key] = old[key];
        else if (!keepEdits || !old.contains(key) || box->value() == old[key].toInt())
            box->setValue(std::as_const(m_settings)[key].toInt());
    };
    fillDelay(m_shutdownDelay, u"shutdown_delay_seconds"_s);
    fillDelay(m_restartDelay, u"restart_delay_seconds"_s);
    fillDelay(m_restartIntoDelay, u"restart_into_delay_seconds"_s);
    if (m_settings.contains(u"allow_notifications")
        && (!keepEdits || !old.contains(u"allow_notifications")
            || m_allowNotifications->isChecked() == old[u"allow_notifications"].toBool()))
        m_allowNotifications->setChecked(std::as_const(m_settings)[u"allow_notifications"].toBool());
    if (!keepEdits || old.isEmpty() || m_allowUnlock->isChecked() == old[u"allow_unlock"].toBool())
        m_allowUnlock->setChecked(std::as_const(m_settings)[u"allow_unlock"].toBool());
}

QJsonObject SettingsWindow::changes() const
{
    QJsonObject changes;
    if (m_settings.isEmpty())
        return changes;
    const auto addDelay = [&](const QSpinBox *box, const QString &key, bool active) {
        if (active && m_settings.contains(key) && box->value() != m_settings[key].toInt())
            changes[key] = box->value();
    };
    addDelay(m_shutdownDelay, u"shutdown_delay_seconds"_s, true);
    addDelay(m_restartDelay, u"restart_delay_seconds"_s, true);
    addDelay(m_restartIntoDelay, u"restart_into_delay_seconds"_s, m_hasOtherSystems);
    if (m_settings.contains(u"allow_notifications")
        && m_allowNotifications->isChecked() != m_settings[u"allow_notifications"].toBool())
        changes[u"allow_notifications"] = m_allowNotifications->isChecked();
    if (m_settings.contains(u"allow_unlock") && m_allowUnlock->isChecked() != m_settings[u"allow_unlock"].toBool())
        changes[u"allow_unlock"] = m_allowUnlock->isChecked();
    if (const QJsonObject choices = m_systems->choices(); choices != m_settings[u"boot_entries"].toObject())
        changes[u"boot_entries"] = choices;
    return changes;
}

void SettingsWindow::applyChanges()
{
    startWaiting();
    m_client->changeSettings(changes(), [this](const AgentClient::Reply &reply) {
        if (reply.ok())
            fillFields(reply.body, false);
        finishWaiting();
        if (reply.ok()) {
            showMessage(MessageArea::Information, tr("Saved."));
            return;
        }
        // Brings up the rejected field when it is in another tab.
        const QString code = reply.body[u"error"][u"code"].toString();
        if (code == u"invalid_delay" && !m_shutdownDelay->isVisible()) {
            m_tabs->setCurrentIndex(Power);
            m_shutdownDelay->setFocus();
        } else if (code == u"invalid_boot_entry") {
            m_tabs->setCurrentIndex(Systems);
            loadSystems(); // the lists have changed
        }
        showRequestError(reply);
        layout()->activate(); // the message has just taken some of the height
        if (focusWidget())
            m_scrolls[m_tabs->currentIndex()]->ensureWidgetVisible(focusWidget());
    });
}
