cmake_minimum_required(VERSION 3.25)

set(APP_VERSION "0.0.0-dev" CACHE STRING "Version shown by the application")
set(APP_ID "io.github.mmacierzanka.ha-computer-link")

project(ha-computer-link-tray LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)
if(NOT CMAKE_BUILD_TYPE)
    set(CMAKE_BUILD_TYPE RelWithDebInfo)
endif()

include(GNUInstallDirs)
include(CTest)

# Svg isn't called directly: its image plugin renders the icons.
find_package(Qt6 6.8 REQUIRED COMPONENTS Core DBus Network Svg Widgets)
find_package(KF6Notifications 6.0 REQUIRED)
find_package(KF6StatusNotifierItem 6.0 REQUIRED)
qt_standard_project_setup(REQUIRES 6.8)

add_compile_options(-Wall -Wextra -Wpedantic -Wshadow)
add_compile_definitions(
    APP_ID="${APP_ID}"
    APP_VERSION="${APP_VERSION}"
    QT_NO_CAST_FROM_ASCII
    QT_NO_CAST_TO_ASCII
)

add_library(core OBJECT
    src/agentclient.cpp src/agentclient.h
    src/desktop.h
    src/messagearea.cpp src/messagearea.h
    src/notifications.cpp src/notifications.h
    src/pairingdialog.cpp src/pairingdialog.h
    src/servicecontrol.cpp src/servicecontrol.h
    src/settingswindow.cpp src/settingswindow.h
    src/texts.cpp src/texts.h
    src/tray.cpp src/tray.h
)
target_include_directories(core PUBLIC src)
target_link_libraries(core PUBLIC Qt6::DBus Qt6::Network Qt6::Widgets KF6::Notifications KF6::StatusNotifierItem)
qt_add_resources(core icons PREFIX /icons BASE data FILES data/${APP_ID}.svg)

qt_add_executable(ha-computer-link-tray src/main.cpp)
target_link_libraries(ha-computer-link-tray PRIVATE core)

install(TARGETS ha-computer-link-tray)
install(FILES data/${APP_ID}.desktop DESTINATION ${CMAKE_INSTALL_DATADIR}/applications)
install(FILES data/${APP_ID}-autostart.desktop
    DESTINATION ${CMAKE_INSTALL_FULL_SYSCONFDIR}/xdg/autostart
    RENAME ${APP_ID}.desktop)
install(FILES data/${APP_ID}.svg DESTINATION ${CMAKE_INSTALL_DATADIR}/icons/hicolor/scalable/apps)
install(FILES
    data/${APP_ID}-symbolic.svg
    data/${APP_ID}-offline-symbolic.svg
    DESTINATION ${CMAKE_INSTALL_DATADIR}/icons/hicolor/symbolic/apps)
install(FILES data/ha-computer-link.notifyrc DESTINATION ${CMAKE_INSTALL_DATADIR}/knotifications6)

if(BUILD_TESTING)
    add_subdirectory(tests)
endif()
