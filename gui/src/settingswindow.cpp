#include "settingswindow.h"

#include "agentclient.h"

#include <QAccessible>
#include <QApplication>
#include <QCheckBox>
#include <QClipboard>
#include <QDialogButtonBox>
#include <QFileDialog>
#include <QFontDatabase>
#include <QFormLayout>
#include <QGroupBox>
#include <QLabel>
#include <QLineEdit>
#include <QMessageBox>
#include <QMimeData>
#include <QPushButton>
#include <QScreen>
#include <QScrollArea>
#include <QScrollBar>
#include <QShortcut>
#include <QSpinBox>
#include <QStyle>
#include <QTabBar>
#include <QTabWidget>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
QLabel *createValueLabel()
{
    auto *label = new QLabel;
    label->setTextFormat(Qt::PlainText);
    label->setWordWrap(true);
    QSizePolicy policy = label->sizePolicy(); // keeps the height-for-width flag
    policy.setHorizontalPolicy(QSizePolicy::Expanding);
    label->setSizePolicy(policy);
    label->setTextInteractionFlags(Qt::TextSelectableByMouse);
    return label;
}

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
}

SettingsWindow::SettingsWindow(AgentClient *client, ServiceControl *service, QWidget *parent)
    : QDialog(parent, Qt::Window)
    , m_client(client)
    , m_service(service)
{
    setWindowTitle(tr("Settings"));

    m_messageIcon = new QLabel;
    m_message = createValueLabel();
    m_messageArea = new QWidget;
    auto *messageRow = new QHBoxLayout(m_messageArea);
    messageRow->setContentsMargins({});
    messageRow->addWidget(m_messageIcon, 0, Qt::AlignTop);
    messageRow->addWidget(m_message, 1);

    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Apply | QDialogButtonBox::Close);
    m_apply = buttons->button(QDialogButtonBox::Apply);
    connect(m_apply, &QPushButton::clicked, this, &SettingsWindow::applyChanges);
    m_close = buttons->button(QDialogButtonBox::Close);
    connect(buttons, &QDialogButtonBox::rejected, this, &QDialog::reject);

    m_tabs = new QTabWidget;
    m_scrolls = {createTab({createServiceSection(), createHomeAssistantSection(), createHttpsSection()}),
                 createTab({createShutdownSection(), createWakeOnLanSection()})};
    m_tabs->addTab(m_scrolls[General], tr("&General"));
    m_tabs->addTab(m_scrolls[Power], tr("&Power"));
    connect(m_tabs, &QTabWidget::currentChanged, this, [this] {
        m_tabChoice.setRemainingTime(0);
        m_tabs->tabBar()->setFocus(); // Qt would choose the first button, which disables the service
        focusNextStep();
    });
    // The tab widget handles these keys only while the focus is inside it. QKeySequence::NextChild lacks them in Plasma.
    for (const auto key : {Qt::CTRL | Qt::Key_Tab, Qt::CTRL | Qt::SHIFT | Qt::Key_Backtab})
        connect(new QShortcut(key, this), &QShortcut::activated, this,
                [this] { m_tabs->setCurrentIndex(m_tabs->currentIndex() == General ? Power : General); });

    auto *layout = new QVBoxLayout(this);
    layout->addWidget(m_tabs, 1);
    layout->addWidget(m_messageArea);
    layout->addWidget(buttons);
    m_apply->setDefault(true); // works only once the button is in the window

    m_clock.setInterval(250ms); // once a second would skip some seconds
    connect(&m_clock, &QTimer::timeout, this, &SettingsWindow::updateTimes);
    connect(client, &AgentClient::changed, this, &SettingsWindow::updateState);
    connect(service, &ServiceControl::changed, this, &SettingsWindow::updateState);

    clearMessage();
    updateState();
    resize(600, m_scrolls[General]->widget()->sizeHint().height() + 80);
}

// Scrolls on small screens, while the tabs, the message and the buttons stay visible.
QScrollArea *SettingsWindow::createTab(const QList<QWidget *> &sections)
{
    auto *content = new QWidget;
    auto *layout = new QVBoxLayout(content);
    for (QWidget *section : sections)
        layout->addWidget(section);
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
    note->setText(tr("Once enabled, the service starts with the computer and the tray icon appears after you log in."));
    auto *form = createForm(section);
    addRow(form, tr("State:"), m_serviceState, m_serviceButton);
    form->addRow(note);
    return section;
}

QWidget *SettingsWindow::createHomeAssistantSection()
{
    auto *section = new QGroupBox(tr("Home Assistant"));
    m_lastContact = createValueLabel();
    m_port = createValueLabel();
    m_tokenState = createValueLabel();
    m_newToken = new QPushButton(tr("&New token…"));
    connect(m_newToken, &QPushButton::clicked, this, &SettingsWindow::createToken);
    auto *form = createForm(section);
    form->addRow(tr("Last contact:"), m_lastContact);
    form->addRow(tr("Network port:"), m_port);
    addRow(form, tr("Token:"), m_tokenState, m_newToken);
    return section;
}

QWidget *SettingsWindow::createShutdownSection()
{
    auto *section = new QGroupBox(tr("Shutdown"));
    m_pending = createValueLabel();
    m_cancel = new QPushButton(tr("Cancel s&hutdown"));
    connect(m_cancel, &QPushButton::clicked, this, &SettingsWindow::cancelShutdown);
    m_delay = new QSpinBox;
    m_delay->setRange(5, 600);
    m_delay->setSuffix(tr(" s"));
    connect(m_delay, &QSpinBox::valueChanged, this, &SettingsWindow::updateButtons);
    auto *form = createForm(section);
    addRow(form, tr("Pending:"), m_pending, m_cancel);
    form->addRow(tr("&Delay:"), m_delay);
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
    auto *form = createForm(section);
    form->addRow(tr("State:"), m_wakeOnLan);
    form->addRow(tr("Interface:"), m_interface);
    addRow(form, tr("MAC address:"), m_mac, m_copyMac);
    return section;
}

QWidget *SettingsWindow::createHttpsSection()
{
    auto *section = new QGroupBox(tr("HTTPS"));
    m_https = new QCheckBox(tr("&Use HTTPS for Home Assistant"));
    connect(m_https, &QCheckBox::toggled, this, &SettingsWindow::updateButtons);
    auto *form = createForm(section);
    form->addRow(m_https);

    const auto addFile = [this, form](const QString &label, const QString &title, QLineEdit *&path,
                                      QPushButton *&browse) {
        path = new QLineEdit;
        connect(path, &QLineEdit::textChanged, this, &SettingsWindow::updateButtons);
        browse = new QPushButton(tr("Browse…"));
        browse->setAccessibleName(title);
        connect(browse, &QPushButton::clicked, this, [this, title, field = path] {
            const QString file = QFileDialog::getOpenFileName(this, title, field->text(),
                                                              tr("PEM files (*.pem *.crt *.cer *.key);;All files (*)"));
            if (!file.isEmpty())
                field->setText(file);
        });
        addRow(form, label, path, browse);
    };
    addFile(tr("C&ertificate:"), tr("Choose the certificate file"), m_certificate, m_browseCertificate);
    addFile(tr("&Key:"), tr("Choose the key file"), m_key, m_browseKey);
    return section;
}

void SettingsWindow::present()
{
    setWindowState(windowState() & ~Qt::WindowMinimized);
    if (!isVisible()) // Qt 6.8 would send another show event to an open window, which resets the fields and the tab
        show();
    raise();
    activateWindow();
}

void SettingsWindow::showEvent(QShowEvent *event)
{
    QDialog::showEvent(event);
    m_clock.start();
    if (event->spontaneous())
        return;
    m_tabs->setCurrentIndex(General);
    m_tabChoice.setRemainingTime(1000);
    // Unsaved changes from the last time are dropped.
    fillFields(m_settings, false);
    clearMessage();
    m_enableFocused = false;
    m_tokenFocused = false;
    m_close->setFocus(); // not on the first button, which disables the service
    m_wasConnected = false; // loads the settings again
    updateState();
}

void SettingsWindow::hideEvent(QHideEvent *event)
{
    QDialog::hideEvent(event);
    m_clock.stop();
}

bool SettingsWindow::event(QEvent *event)
{
    const bool result = QDialog::event(event);
    if (event->type() == QEvent::LayoutRequest)
        growToFit();
    return result;
}

bool SettingsWindow::eventFilter(QObject *watched, QEvent *event)
{
    if (event->type() == QEvent::LayoutRequest)
        QMetaObject::invokeMethod(this, &SettingsWindow::growToFit, Qt::QueuedConnection);
    return QDialog::eventFilter(watched, event);
}

// Makes room for text that got longer, as far as the screen allows. Leaves the size chosen by the user alone otherwise.
void SettingsWindow::growToFit()
{
    // Only the visible tab has its final size, but the other one gets the same.
    const QScrollArea *current = m_scrolls[m_tabs->currentIndex()];
    const QWidget *viewport = current->viewport();
    int contentWidth = 0;
    int contentHeight = 0;
    for (const QScrollArea *scroll : std::as_const(m_scrolls)) {
        contentWidth = qMax(contentWidth, scroll->widget()->minimumSizeHint().width());
        contentHeight = qMax(contentHeight, scroll->widget()->layout()->totalHeightForWidth(viewport->width()));
    }
    setMinimumWidth(contentWidth + current->verticalScrollBar()->sizeHint().width() + width() - current->width());
    const int needed = contentHeight + height() - viewport->height();
    if (needed > m_neededHeight && height() >= m_neededHeight) {
        const int available = screen()->availableGeometry().height() - (frameGeometry().height() - height());
        resize(width(), qMax(height(), qMin(needed, available)));
    }
    m_neededHeight = needed;
}

void SettingsWindow::updateState()
{
    if (!isVisible())
        return;
    const bool connected = m_client->isConnected();
    if (connected && !m_wasConnected)
        loadSettings();
    m_wasConnected = connected;
    if (m_message->text() == Texts::cancelFailed() && !m_client->shutdownAt().isValid())
        clearMessage();

    const ServiceView service = Texts::service(m_service->info(), connected);
    m_action = service.action;
    m_serviceState->setText(service.text);
    if (m_action == ServiceAction::Enable)
        m_serviceButton->setText(tr("Enable &service"));
    else if (m_action == ServiceAction::Disable)
        m_serviceButton->setText(tr("Disable &service"));
    else
        m_serviceButton->setText(tr("Restart &service"));
    m_serviceButton->setVisible(m_action != ServiceAction::None);

    const QJsonObject &status = m_client->status();
    const QJsonObject network = connected ? status[u"network"].toObject() : QJsonObject();
    const QString unavailable = tr("Unknown while the service isn't running");
    m_port->setText(connected ? Texts::networkPort(status) : unavailable);
    m_tokenState->setText(connected ? Texts::token(status) : unavailable);
    m_wakeOnLan->setText(connected ? Texts::wakeOnLan(status) : unavailable);
    m_interface->setText(network[u"interface"].toString(tr("–")));
    m_mac->setText(network[u"mac"].toString(tr("–")));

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
    const QString unavailable = tr("Unknown while the service isn't running");
    m_lastContact->setText(connected ? Texts::lastContact(m_client->status(), now) : unavailable);
    if (!connected)
        m_pending->setText(unavailable);
    else
        m_pending->setText(at.isValid() ? Texts::countdown(at, now) : tr("None"));
}

void SettingsWindow::updateButtons()
{
    const bool connected = m_client->isConnected();
    const bool editable = connected && !m_waiting && !m_settings.isEmpty();
    m_serviceButton->setEnabled(!m_waiting);
    m_newToken->setEnabled(connected && !m_waiting);
    m_cancel->setEnabled(connected && m_client->shutdownAt().isValid());
    m_copyMac->setEnabled(connected && m_client->status()[u"network"].isObject());
    m_delay->setEnabled(editable);
    m_https->setEnabled(editable);
    for (QWidget *widget : std::initializer_list<QWidget *>{m_certificate, m_browseCertificate, m_key, m_browseKey})
        widget->setEnabled(editable && m_https->isChecked());
    m_apply->setEnabled(editable && !changes().isEmpty());
}

void SettingsWindow::focusNextStep()
{
    if (m_waiting || m_tabs->currentIndex() != General)
        return;
    if (m_action == ServiceAction::Enable) {
        if (!m_enableFocused)
            m_serviceButton->setFocus();
        m_enableFocused = true;
    } else if (m_client->isConnected() && !m_client->status()[u"token"][u"configured"].toBool() && !m_tokenFocused) {
        m_tokenFocused = true;
        m_newToken->setFocus();
        showMessage(MessageKind::Information, tr("Next step: create a token and enter it in Home Assistant."));
    }
}

// Brings up the rejected field when it is in the other tab.
void SettingsWindow::showField(const QString &errorCode)
{
    QWidget *field = nullptr;
    if (errorCode == u"invalid_delay")
        field = m_delay;
    else if (errorCode == u"key_unreadable")
        field = m_key;
    else if (errorCode.startsWith(u"certificate_") || errorCode == u"key_mismatch")
        field = m_certificate;
    if (!field || field->isVisible())
        return;
    m_tabs->setCurrentIndex(field == m_delay ? Power : General);
    field->setFocus();
}

void SettingsWindow::showMessage(MessageKind kind, const QString &text)
{
    const auto icon =
        kind == MessageKind::Information ? QStyle::SP_MessageBoxInformation : QStyle::SP_MessageBoxWarning;
    const int size = style()->pixelMetric(QStyle::PM_SmallIconSize);
    m_messageIcon->setPixmap(style()->standardIcon(icon).pixmap(size));
    m_message->setText(text);
    m_messageArea->show();
    QAccessibleAnnouncementEvent announcement(m_message, text);
    QAccessible::updateAccessibility(&announcement);
}

void SettingsWindow::clearMessage()
{
    if (m_waiting) {
        showMessage(MessageKind::Information, tr("Waiting for authorization…"));
    } else {
        m_message->clear();
        m_messageArea->hide();
    }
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
    const auto done = [this](const QDBusError &error) {
        finishWaiting();
        if (error.isValid())
            showMessage(error.type() == QDBusError::AccessDenied ? MessageKind::Information : MessageKind::Warning,
                        error.message());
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
            showMessage(MessageKind::Warning, Texts::cancelFailed());
    });
}

void SettingsWindow::createToken()
{
    if (m_client->status()[u"token"][u"configured"].toBool()) {
        QMessageBox question(QMessageBox::Warning, tr("New token"), tr("Replace the current token?"),
                             QMessageBox::Cancel, this);
        question.setInformativeText(
            tr("The current token stops working immediately. Home Assistant can't reach this computer until you enter "
               "the new one there."));
        const auto *replace = question.addButton(tr("&Replace token"), QMessageBox::AcceptRole);
        question.setDefaultButton(QMessageBox::Cancel);
        question.exec();
        if (question.clickedButton() != replace)
            return;
    }
    startWaiting();
    m_client->createToken([this](const AgentClient::Reply &reply) {
        finishWaiting();
        if (reply.ok())
            showToken(reply.body[u"token"].toString());
        else
            showMessage(reply.status == 403 ? MessageKind::Information : MessageKind::Warning,
                        Texts::requestError(reply.status, reply.body));
    });
}

void SettingsWindow::showToken(const QString &token)
{
    auto *dialog = new QDialog(this);
    dialog->setAttribute(Qt::WA_DeleteOnClose);
    dialog->setWindowTitle(tr("New token"));

    auto *field = new QLineEdit(token);
    field->setReadOnly(true);
    field->setFont(QFontDatabase::systemFont(QFontDatabase::FixedFont));
    field->setMinimumWidth(field->fontMetrics().horizontalAdvance(token) + 24);
    field->setCursorPosition(0);
    auto *label = new QLabel(tr("&Token for Home Assistant:"));
    label->setBuddy(field);
    auto *copy = new QPushButton(tr("C&opy"));
    copy->setAccessibleName(tr("Copy the token"));
    connect(copy, &QPushButton::clicked, dialog, [token] {
        auto *clip = new QMimeData;
        clip->setText(token);
        // Keeps the token out of the clipboard history.
        clip->setData(u"x-kde-passwordManagerHint"_s, "secret");
        QApplication::clipboard()->setMimeData(clip);
    });
    auto *note = new QLabel(tr("Copy it now, it won't be shown again."));
    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Close);
    connect(buttons, &QDialogButtonBox::rejected, dialog, &QDialog::reject);

    auto *layout = new QVBoxLayout(dialog);
    layout->addWidget(label);
    layout->addLayout(createRow(field, copy));
    layout->addWidget(note);
    layout->addWidget(buttons);

    // The window may have been closed while waiting for the authorization.
    if (!isVisible())
        present();
    copy->setFocus();
    dialog->open();
}

void SettingsWindow::loadSettings()
{
    m_client->loadSettings([this](const AgentClient::Reply &reply) {
        if (!reply.ok()) {
            showMessage(MessageKind::Warning, Texts::requestError(reply.status, reply.body));
            return;
        }
        fillFields(reply.body, true);
        updateButtons();
    });
}

void SettingsWindow::fillFields(QJsonObject settings, bool keepEdits)
{
    const QJsonObject old = std::exchange(m_settings, std::move(settings));
    const QJsonObject &current = m_settings; // reading a non-const object by key would add the key
    const QJsonValue oldHttps = old[u"https"];
    const QJsonValue https = current[u"https"];
    const bool all = !keepEdits || old.isEmpty();
    if (all || m_delay->value() == old[u"shutdown_delay_seconds"].toInt())
        m_delay->setValue(current[u"shutdown_delay_seconds"].toInt());
    if (all || m_https->isChecked() == oldHttps[u"enabled"].toBool())
        m_https->setChecked(https[u"enabled"].toBool());
    if (all || m_certificate->text() == oldHttps[u"cert_file"].toString())
        m_certificate->setText(https[u"cert_file"].toString());
    if (all || m_key->text() == oldHttps[u"key_file"].toString())
        m_key->setText(https[u"key_file"].toString());
}

QJsonObject SettingsWindow::changes() const
{
    QJsonObject result;
    if (m_settings.isEmpty())
        return result;
    if (m_delay->value() != m_settings[u"shutdown_delay_seconds"].toInt())
        result[u"shutdown_delay_seconds"] = m_delay->value();
    // Field by field, because the daemon may know more fields than this application.
    // The paths can't be edited while HTTPS is off, so they aren't sent then.
    const QJsonValue current = m_settings[u"https"];
    QJsonObject https;
    if (m_https->isChecked() != current[u"enabled"].toBool())
        https[u"enabled"] = m_https->isChecked();
    if (m_https->isChecked() && m_certificate->text() != current[u"cert_file"].toString())
        https[u"cert_file"] = m_certificate->text();
    if (m_https->isChecked() && m_key->text() != current[u"key_file"].toString())
        https[u"key_file"] = m_key->text();
    if (!https.isEmpty())
        result[u"https"] = https;
    return result;
}

void SettingsWindow::applyChanges()
{
    const bool hadHttps = m_settings[u"https"][u"enabled"].toBool();
    startWaiting();
    m_client->changeSettings(changes(), [this, hadHttps](const AgentClient::Reply &reply) {
        if (reply.ok())
            fillFields(reply.body, false);
        finishWaiting();
        if (!reply.ok()) {
            showField(reply.body[u"error"][u"code"].toString());
            showMessage(reply.status == 403 ? MessageKind::Information : MessageKind::Warning,
                        Texts::requestError(reply.status, reply.body));
            layout()->activate(); // the message has just taken some of the height
            m_scrolls[m_tabs->currentIndex()]->ensureWidgetVisible(focusWidget());
            return;
        }
        const bool hasHttps = m_settings[u"https"][u"enabled"].toBool();
        if (hasHttps == hadHttps) {
            showMessage(MessageKind::Information, tr("Saved."));
            return;
        }
        showMessage(MessageKind::Information,
                    hasHttps ? tr("Saved. Now turn HTTPS on for this computer in Home Assistant too.")
                             : tr("Saved. Now turn HTTPS off for this computer in Home Assistant too."));
    });
}
