from django.http import HttpResponse
from django.urls import path
from django.views.decorators.http import require_safe

from . import views


@require_safe
def favicon(request):
    svg = (
        '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32">'
        '<rect width="32" height="32" rx="7" fill="#131d2a"/>'
        '<path d="M5 6h6l5 14 5-14h6l-8 21h-6Z" fill="#73c8fa"/>'
        '</svg>'
    )
    return HttpResponse(svg, content_type="image/svg+xml",
                        headers={"Cache-Control": "public, max-age=86400"})


urlpatterns = [
    path("", views.index),
    path("api/services/", views.services),
    path("api/deployments/", views.deployments),
    path("api/logos/", views.logos),
    path("api/icons/", views.icons),
    path("api/apps/", views.edit_app),
    path("favicon.ico", favicon),
]

